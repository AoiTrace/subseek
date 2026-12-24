package speedbench

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// Service orchestrates on-demand multi-thread speedtest batches, historical curves,
// and template-vs-rendered config diffs. When idle, zero background goroutines run.
type Service struct {
	db               *sql.DB
	nodes            NodeProvider
	testers          HomeTesterDispatcher
	localRunner      LocalRunner
	templateRenderer TemplateRenderer
	cfProbeURL          string
	allowPrivateTestURL bool
	nowFn               func() time.Time

	mu            sync.Mutex
	activeCancels map[string]context.CancelFunc
	activeWorkers atomic.Int32
	wg            sync.WaitGroup
}

// NewService constructs a speedbench Service and ensures its SQLite schema exists.
func NewService(ctx context.Context, deps Deps) (*Service, error) {
	if deps.DB == nil {
		return nil, fmt.Errorf("%w: DB is required", ErrInvalidInput)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := EnsureSchema(ctx, deps.DB); err != nil {
		return nil, err
	}
	nowFn := deps.Clock
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	cfURL := strings.TrimSpace(deps.CFProbeURL)
	if cfURL == "" {
		cfURL = DefaultCFProbeURL
	}
	localRunner := deps.LocalRunner
	if localRunner == nil {
		localRunner = &DefaultLocalRunner{
			CFProbeURL:          cfURL,
			AllowPrivateTestURL: deps.AllowPrivateTestURL,
		}
	}
	return &Service{
		db:               deps.DB,
		nodes:            deps.Nodes,
		testers:          deps.Testers,
		localRunner:      localRunner,
		templateRenderer: deps.TemplateRenderer,
		cfProbeURL:          cfURL,
		allowPrivateTestURL: deps.AllowPrivateTestURL,
		nowFn:               nowFn,
		activeCancels:    make(map[string]context.CancelFunc),
	}, nil
}

func (s *Service) now() time.Time {
	return s.nowFn().UTC()
}

// ActiveBatchWorkers returns the count of running batch goroutines (strictly 0 when idle).
func (s *Service) ActiveBatchWorkers() int32 {
	return s.activeWorkers.Load()
}

// Shutdown cancels all running batches and waits for their goroutines to terminate.
func (s *Service) Shutdown() {
	s.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.activeCancels))
	for _, fn := range s.activeCancels {
		cancels = append(cancels, fn)
	}
	s.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	s.wg.Wait()
}

// CreateAndStartBatch validates parameters, persists a batch job + items, and launches
// an on-demand worker goroutine that exits immediately upon completion or cancellation.
func (s *Service) CreateAndStartBatch(ctx context.Context, req BatchCreateRequest, createdBy string) (BatchJob, error) {
	if len(req.NodeIDs) == 0 {
		return BatchJob{}, fmt.Errorf("%w: node_ids cannot be empty", ErrInvalidInput)
	}
	source := strings.ToLower(strings.TrimSpace(req.Source))
	if source == "" {
		if req.TesterID > 0 {
			source = SourceHomeTester
		} else {
			source = SourceMasterLocal
		}
	}
	if source != SourceMasterLocal && source != SourceHomeTester {
		return BatchJob{}, fmt.Errorf("%w: source must be master_local or home_tester", ErrInvalidInput)
	}
	if source == SourceHomeTester {
		if req.TesterID <= 0 {
			return BatchJob{}, fmt.Errorf("%w: tester_id is required for home_tester source", ErrInvalidInput)
		}
		if s.testers == nil || !s.testers.IsOnline(req.TesterID) {
			return BatchJob{}, ErrTesterOffline
		}
	} else {
		req.TesterID = 0
	}

	threads := req.Threads
	if threads == 0 {
		threads = DefaultThreads
	}
	if !isValidThread(threads) {
		return BatchJob{}, fmt.Errorf("%w: threads must be one of 1, 8, 16, 32, 64", ErrInvalidInput)
	}
	packetMB := req.PacketSizeMB
	if packetMB == 0 {
		packetMB = DefaultPacketSizeMB
	}
	if !isValidPacketSizeMB(packetMB) {
		return BatchJob{}, fmt.Errorf("%w: packet_size_mb must be one of 1, 2, 4, 8, 16", ErrInvalidInput)
	}
	durationSec := req.DurationSec
	if durationSec == 0 {
		durationSec = DefaultDurationSec
	}
	if durationSec < 1 || durationSec > 30 {
		return BatchJob{}, fmt.Errorf("%w: duration_sec must be between 1 and 30", ErrInvalidInput)
	}
	if testURL := strings.TrimSpace(req.TestURL); testURL != "" {
		if err := validateTestURL(ctx, testURL, s.allowPrivateTestURL); err != nil {
			return BatchJob{}, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		req.TestURL = testURL
	}

	// Deduplicate node IDs while preserving caller ordering.
	seen := make(map[int64]struct{}, len(req.NodeIDs))
	nodeInfos := make([]NodeInfo, 0, len(req.NodeIDs))
	for _, nid := range req.NodeIDs {
		if nid <= 0 {
			continue
		}
		if _, dup := seen[nid]; dup {
			continue
		}
		seen[nid] = struct{}{}
		info, err := s.getNode(ctx, nid)
		if err != nil {
			return BatchJob{}, fmt.Errorf("load node %d: %w", nid, err)
		}
		nodeInfos = append(nodeInfos, info)
	}
	if len(nodeInfos) == 0 {
		return BatchJob{}, fmt.Errorf("%w: no valid nodes found", ErrInvalidInput)
	}

	batchID := "sb-" + uuid.NewString()
	nowStr := formatDBTime(s.now())

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BatchJob{}, err
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO speedbench_batches (
			id, source, tester_id, threads, packet_size_mb, duration_sec, latency_only, test_url,
			status, total, created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, batchID, source, req.TesterID, threads, packetMB, durationSec, boolInt(req.LatencyOnly),
		strings.TrimSpace(req.TestURL), BatchRunning, len(nodeInfos), strings.TrimSpace(createdBy), nowStr, nowStr)
	if err != nil {
		return BatchJob{}, err
	}

	for idx, info := range nodeInfos {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO speedbench_batch_items (batch_id, node_id, node_name, seq, status)
			VALUES (?, ?, ?, ?, ?)
		`, batchID, info.ID, info.Name, idx+1, ItemPending); err != nil {
			return BatchJob{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return BatchJob{}, err
	}

	// Launch on-demand batch worker decoupled from HTTP request context.
	runCtx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.activeCancels[batchID] = cancel
	s.mu.Unlock()

	s.activeWorkers.Add(1)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.activeWorkers.Add(-1)
		defer func() {
			cancel()
			s.mu.Lock()
			delete(s.activeCancels, batchID)
			s.mu.Unlock()
		}()
		s.executeBatch(runCtx, batchID, source, req.TesterID, threads, packetMB, durationSec, req.LatencyOnly, strings.TrimSpace(req.TestURL), strings.TrimSpace(createdBy), nodeInfos)
	}()

	return s.GetBatch(ctx, batchID)
}

func (s *Service) executeBatch(
	ctx context.Context,
	batchID, source string,
	testerID int64,
	threads, packetMB, durationSec int,
	latencyOnly bool,
	testURL, testedBy string,
	nodes []NodeInfo,
) {
	completed, succeeded, failed, cancelled := 0, 0, 0, 0

	for _, node := range nodes {
		if ctx.Err() != nil {
			cancelled++
			completed++
			_, _ = s.db.Exec(`
				UPDATE speedbench_batch_items
				SET status = ?, finished_at = ?
				WHERE batch_id = ? AND node_id = ? AND status = ?
			`, ItemCancelled, formatDBTime(s.now()), batchID, node.ID, ItemPending)
			continue
		}

		startStr := formatDBTime(s.now())
		_, _ = s.db.Exec(`
			UPDATE speedbench_batches
			SET current_node_id = ?, current_node_name = ?, current_mbps = 0, updated_at = ?
			WHERE id = ?
		`, node.ID, node.Name, startStr, batchID)
		_, _ = s.db.Exec(`
			UPDATE speedbench_batch_items
			SET status = ?, started_at = ?
			WHERE batch_id = ? AND node_id = ?
		`, ItemRunning, startStr, batchID, node.ID)

		pReq := ProbeRequest{
			Node:         node,
			Source:       source,
			TesterID:     testerID,
			Threads:      threads,
			PacketSizeMB: packetMB,
			DurationSec:  durationSec,
			LatencyOnly:  latencyOnly,
			TestURL:      testURL,
		}

		var (
			res ProbeResult
			err error
		)
		if source == SourceHomeTester && s.testers != nil {
			res, err = s.testers.Dispatch(ctx, testerID, pReq)
		} else {
			res, err = s.localRunner.Run(ctx, pReq)
		}

		// Ensure trimmed Cloudflare 204 latency consistency when raw samples are supplied.
		if len(res.LatencySamplesMs) > 0 {
			res.LatencyMs = TrimmedCloudflareLatency(res.LatencySamplesMs)
		}

		finishStr := formatDBTime(s.now())
		itemStatus := ItemOK
		errMsg := ""
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			itemStatus = ItemCancelled
			errMsg = "cancelled"
			cancelled++
		} else if err != nil {
			itemStatus = ItemFailed
			errMsg = err.Error()
			failed++
		} else {
			succeeded++
		}
		completed++

		samplesJSON := encodeSamples(res.LatencySamplesMs)
		_, _ = s.db.Exec(`
			UPDATE speedbench_batch_items
			SET status = ?, down_mbps = ?, latency_ms = ?, latency_samples_json = ?,
			    bytes = ?, duration_ms = ?, egress_ip = ?, egress_location = ?,
			    error = ?, finished_at = ?
			WHERE batch_id = ? AND node_id = ?
		`, itemStatus, res.DownMbps, res.LatencyMs, samplesJSON,
			res.Bytes, res.DurationMs, res.EgressIP, res.EgressLocation,
			errMsg, finishStr, batchID, node.ID)

		if itemStatus != ItemCancelled {
			_, _ = s.db.Exec(`
				INSERT INTO speedbench_history (
					batch_id, node_id, node_name, source, tester_id,
					threads, packet_size_mb, duration_sec, latency_only,
					down_mbps, latency_ms, latency_samples_json,
					bytes, duration_ms, egress_ip, egress_location,
					status, error, tested_by, created_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, batchID, node.ID, node.Name, source, testerID,
				threads, packetMB, durationSec, boolInt(latencyOnly),
				res.DownMbps, res.LatencyMs, samplesJSON,
				res.Bytes, res.DurationMs, res.EgressIP, res.EgressLocation,
				itemStatus, errMsg, testedBy, finishStr)
		}

		_, _ = s.db.Exec(`
			UPDATE speedbench_batches
			SET completed = ?, succeeded = ?, failed = ?, cancelled = ?,
			    current_mbps = ?, updated_at = ?
			WHERE id = ?
		`, completed, succeeded, failed, cancelled, res.DownMbps, finishStr, batchID)
	}

	finalStatus := BatchCompleted
	if cancelled > 0 && ctx.Err() != nil {
		finalStatus = BatchCancelled
	} else if succeeded == 0 && failed > 0 {
		finalStatus = BatchFailed
	}
	endStr := formatDBTime(s.now())
	_, _ = s.db.Exec(`
		UPDATE speedbench_batches
		SET status = ?, completed = ?, succeeded = ?, failed = ?, cancelled = ?,
		    current_node_id = 0, current_node_name = '', finished_at = ?, updated_at = ?
		WHERE id = ?
	`, finalStatus, completed, succeeded, failed, cancelled, endStr, endStr, batchID)
}

// CancelBatch cancels a running batch and marks pending items as cancelled.
func (s *Service) CancelBatch(ctx context.Context, batchID string) (BatchJob, error) {
	batchID = strings.TrimSpace(batchID)
	s.mu.Lock()
	cancel, ok := s.activeCancels[batchID]
	s.mu.Unlock()
	if ok && cancel != nil {
		cancel()
	}
	nowStr := formatDBTime(s.now())
	_, _ = s.db.ExecContext(ctx, `
		UPDATE speedbench_batch_items SET status = ?, finished_at = ?
		WHERE batch_id = ? AND status = ?
	`, ItemCancelled, nowStr, batchID, ItemPending)
	if !ok {
		_, _ = s.db.ExecContext(ctx, `
			UPDATE speedbench_batches SET status = ?, updated_at = ?, finished_at = COALESCE(finished_at, ?)
			WHERE id = ? AND status IN ('pending','running')
		`, BatchCancelled, nowStr, nowStr, batchID)
	}
	return s.GetBatch(ctx, batchID)
}

// GetBatch retrieves a batch job with all item results.
func (s *Service) GetBatch(ctx context.Context, batchID string) (BatchJob, error) {
	var (
		job         BatchJob
		latencyOnly int
		createdRaw  string
		updatedRaw  string
		finishedRaw sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, source, tester_id, threads, packet_size_mb, duration_sec, latency_only, test_url,
		       status, total, completed, succeeded, failed, cancelled,
		       current_node_id, current_node_name, current_mbps,
		       created_by, created_at, updated_at, finished_at
		FROM speedbench_batches WHERE id = ?
	`, strings.TrimSpace(batchID)).Scan(
		&job.ID, &job.Source, &job.TesterID, &job.Threads, &job.PacketSizeMB, &job.DurationSec,
		&latencyOnly, &job.TestURL, &job.Status, &job.Total, &job.Completed, &job.Succeeded,
		&job.Failed, &job.Cancelled, &job.CurrentNodeID, &job.CurrentNodeName, &job.CurrentMbps,
		&job.CreatedBy, &createdRaw, &updatedRaw, &finishedRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return BatchJob{}, ErrNotFound
	}
	if err != nil {
		return BatchJob{}, err
	}
	job.LatencyOnly = latencyOnly != 0
	job.CreatedAt = parseDBTime(createdRaw)
	job.UpdatedAt = parseDBTime(updatedRaw)
	job.FinishedAt = parseDBTimePtr(finishedRaw)
	if job.Total > 0 {
		job.ProgressPct = job.Completed * 100 / job.Total
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, batch_id, node_id, node_name, seq, status, down_mbps, latency_ms,
		       latency_samples_json, bytes, duration_ms, egress_ip, egress_location,
		       error, started_at, finished_at
		FROM speedbench_batch_items WHERE batch_id = ? ORDER BY seq ASC, id ASC
	`, job.ID)
	if err != nil {
		return BatchJob{}, err
	}
	defer rows.Close()
	job.Items = make([]BatchItem, 0, job.Total)
	for rows.Next() {
		var (
			it          BatchItem
			samplesJSON string
			startedRaw  sql.NullString
			finishedIT  sql.NullString
		)
		if err := rows.Scan(
			&it.ID, &it.BatchID, &it.NodeID, &it.NodeName, &it.Seq, &it.Status,
			&it.DownMbps, &it.LatencyMs, &samplesJSON, &it.Bytes, &it.DurationMs,
			&it.EgressIP, &it.EgressLocation, &it.Error, &startedRaw, &finishedIT,
		); err != nil {
			return BatchJob{}, err
		}
		it.LatencySamplesMs = decodeSamples(samplesJSON)
		it.StartedAt = parseDBTimePtr(startedRaw)
		it.FinishedAt = parseDBTimePtr(finishedIT)
		job.Items = append(job.Items, it)
	}
	return job, rows.Err()
}

// ListBatches lists recent batch speedtest jobs.
func (s *Service) ListBatches(ctx context.Context, limit int) ([]BatchJob, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, source, tester_id, threads, packet_size_mb, duration_sec, latency_only, test_url,
		       status, total, completed, succeeded, failed, cancelled,
		       current_node_id, current_node_name, current_mbps,
		       created_by, created_at, updated_at, finished_at
		FROM speedbench_batches ORDER BY created_at DESC, id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]BatchJob, 0)
	for rows.Next() {
		var (
			job         BatchJob
			latencyOnly int
			createdRaw  string
			updatedRaw  string
			finishedRaw sql.NullString
		)
		if err := rows.Scan(
			&job.ID, &job.Source, &job.TesterID, &job.Threads, &job.PacketSizeMB, &job.DurationSec,
			&latencyOnly, &job.TestURL, &job.Status, &job.Total, &job.Completed, &job.Succeeded,
			&job.Failed, &job.Cancelled, &job.CurrentNodeID, &job.CurrentNodeName, &job.CurrentMbps,
			&job.CreatedBy, &createdRaw, &updatedRaw, &finishedRaw,
		); err != nil {
			return nil, err
		}
		job.LatencyOnly = latencyOnly != 0
		job.CreatedAt = parseDBTime(createdRaw)
		job.UpdatedAt = parseDBTime(updatedRaw)
		job.FinishedAt = parseDBTimePtr(finishedRaw)
		if job.Total > 0 {
			job.ProgressPct = job.Completed * 100 / job.Total
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

// ListHistory returns historical speedtest measurements ordered chronologically (oldest -> newest)
// for Recharts dual-axis curves when nodeID > 0, or newest first when nodeID == 0.
func (s *Service) ListHistory(ctx context.Context, nodeID int64, limit int) ([]HistoryPoint, error) {
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	var (
		q    string
		args []any
	)
	if nodeID > 0 {
		q = `SELECT id, batch_id, node_id, node_name, source, tester_id, threads, packet_size_mb, duration_sec,
		            latency_only, down_mbps, latency_ms, latency_samples_json, bytes, duration_ms,
		            egress_ip, egress_location, status, error, tested_by, created_at
		     FROM (
		         SELECT * FROM speedbench_history WHERE node_id = ? ORDER BY id DESC LIMIT ?
		     ) ORDER BY id ASC`
		args = []any{nodeID, limit}
	} else {
		q = `SELECT id, batch_id, node_id, node_name, source, tester_id, threads, packet_size_mb, duration_sec,
		            latency_only, down_mbps, latency_ms, latency_samples_json, bytes, duration_ms,
		            egress_ip, egress_location, status, error, tested_by, created_at
		     FROM speedbench_history ORDER BY id DESC LIMIT ?`
		args = []any{limit}
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]HistoryPoint, 0)
	for rows.Next() {
		hp, err := scanHistoryPoint(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, hp)
	}
	return out, rows.Err()
}

// ListLatest returns the most recent speedbench measurement per node.
func (s *Service) ListLatest(ctx context.Context) ([]HistoryPoint, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, batch_id, node_id, node_name, source, tester_id, threads, packet_size_mb, duration_sec,
		       latency_only, down_mbps, latency_ms, latency_samples_json, bytes, duration_ms,
		       egress_ip, egress_location, status, error, tested_by, created_at
		FROM speedbench_history
		WHERE id IN (SELECT MAX(id) FROM speedbench_history GROUP BY node_id)
		ORDER BY node_id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]HistoryPoint, 0)
	for rows.Next() {
		hp, err := scanHistoryPoint(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, hp)
	}
	return out, rows.Err()
}

func scanHistoryPoint(scanner interface{ Scan(...any) error }) (HistoryPoint, error) {
	var (
		hp          HistoryPoint
		latencyOnly int
		samplesJSON string
		createdRaw  string
	)
	if err := scanner.Scan(
		&hp.ID, &hp.BatchID, &hp.NodeID, &hp.NodeName, &hp.Source, &hp.TesterID,
		&hp.Threads, &hp.PacketSizeMB, &hp.DurationSec, &latencyOnly,
		&hp.DownMbps, &hp.LatencyMs, &samplesJSON, &hp.Bytes, &hp.DurationMs,
		&hp.EgressIP, &hp.EgressLocation, &hp.Status, &hp.Error, &hp.TestedBy, &createdRaw,
	); err != nil {
		return HistoryPoint{}, err
	}
	hp.LatencyOnly = latencyOnly != 0
	hp.LatencySamplesMs = decodeSamples(samplesJSON)
	hp.CreatedAt = parseDBTime(createdRaw)
	return hp, nil
}

func (s *Service) getNode(ctx context.Context, nodeID int64) (NodeInfo, error) {
	if s.nodes != nil {
		return s.nodes.GetNode(ctx, nodeID)
	}
	var (
		n       NodeInfo
		enabled int
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, node_name, protocol, clash_config, raw_url, enabled
		FROM nodes WHERE id = ?
	`, nodeID).Scan(&n.ID, &n.Name, &n.Protocol, &n.ClashConfig, &n.RawURL, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return NodeInfo{}, ErrNotFound
	}
	if err != nil {
		return NodeInfo{}, err
	}
	n.Enabled = enabled != 0
	return n, nil
}

func (s *Service) listNodes(ctx context.Context) ([]NodeInfo, error) {
	if s.nodes != nil {
		return s.nodes.ListNodes(ctx)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, node_name, protocol, clash_config, raw_url, enabled
		FROM nodes ORDER BY id ASC
	`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return []NodeInfo{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := make([]NodeInfo, 0)
	for rows.Next() {
		var (
			n       NodeInfo
			enabled int
		)
		if err := rows.Scan(&n.ID, &n.Name, &n.Protocol, &n.ClashConfig, &n.RawURL, &enabled); err != nil {
			return nil, err
		}
		n.Enabled = enabled != 0
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Service) listTesters(ctx context.Context) ([]HomeTesterInfo, error) {
	if s.testers != nil {
		return s.testers.ListTesters(ctx)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, last_seen FROM speed_testers ORDER BY id DESC
	`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return []HomeTesterInfo{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := make([]HomeTesterInfo, 0)
	for rows.Next() {
		var (
			t       HomeTesterInfo
			lastRaw sql.NullString
		)
		if err := rows.Scan(&t.ID, &t.Name, &lastRaw); err != nil {
			return nil, err
		}
		t.LastSeen = parseDBTimePtr(lastRaw)
		t.Online = false
		out = append(out, t)
	}
	return out, rows.Err()
}

func validateTestURL(ctx context.Context, raw string, allowPrivate bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return errors.New("test_url must be a valid URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return errors.New("test_url scheme must be http or https")
	}
	if allowPrivate {
		return nil
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || host == "metadata.google.internal" {
		return errors.New("test_url cannot target local or metadata host")
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedSSRFIP(ip) {
			return errors.New("test_url cannot target loopback, private, link-local, or metadata IP")
		}
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if ips, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host); err == nil {
		for _, addr := range ips {
			if isBlockedSSRFIP(addr.IP) {
				return errors.New("test_url resolves to a forbidden private or loopback IP")
			}
		}
	}
	return nil
}

func isBlockedSSRFIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
		if v4[0] == 169 && v4[1] == 254 {
			return true
		}
	}
	return false
}

func (s *Service) listTemplates(ctx context.Context) ([]TemplateSummary, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, category, COALESCE(rule_source, '')
		FROM templates ORDER BY id ASC
	`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return []TemplateSummary{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := make([]TemplateSummary, 0)
	for rows.Next() {
		var t TemplateSummary
		if err := rows.Scan(&t.ID, &t.Name, &t.Category, &t.Source); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
