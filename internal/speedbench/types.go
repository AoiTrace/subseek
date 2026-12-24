package speedbench

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	SourceMasterLocal = "master_local"
	SourceHomeTester  = "home_tester"

	BatchPending   = "pending"
	BatchRunning   = "running"
	BatchCompleted = "completed"
	BatchCancelled = "cancelled"
	BatchFailed    = "failed"

	ItemPending   = "pending"
	ItemRunning   = "running"
	ItemOK        = "ok"
	ItemFailed    = "failed"
	ItemCancelled = "cancelled"

	DefaultThreads       = 8
	DefaultPacketSizeMB  = 4
	DefaultDurationSec   = 8
	DefaultCFProbeURL    = "https://cp.cloudflare.com/generate_204"
	DefaultCFSamples     = 3
	DefaultEgressIPURL   = "https://api.ipify.org"
	DefaultContextLines  = 3
	DefaultDownloadURL   = "https://speed.cloudflare.com/__down"
)

var (
	// ValidThreads lists the supported multi-thread concurrency tiers.
	ValidThreads = []int{1, 8, 16, 32, 64}
	// ValidPacketSizesMB lists the supported packet/chunk sizes in MiB.
	ValidPacketSizesMB = []int{1, 2, 4, 8, 16}

	ErrNotFound     = errors.New("speedbench: record not found")
	ErrInvalidInput = errors.New("speedbench: invalid input")
	ErrTesterOffline = errors.New("speedbench: home tester is offline")
)

// NodeInfo is a narrow view of a proxy node eligible for speed testing.
type NodeInfo struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Protocol    string `json:"protocol"`
	ClashConfig string `json:"clash_config,omitempty"`
	RawURL      string `json:"raw_url,omitempty"`
	Enabled     bool   `json:"enabled"`
}

// NodeProvider retrieves nodes for batch execution and workbench selection.
type NodeProvider interface {
	GetNode(ctx context.Context, nodeID int64) (NodeInfo, error)
	ListNodes(ctx context.Context) ([]NodeInfo, error)
}

// HomeTesterInfo describes one reverse-WSS home speedtest worker.
type HomeTesterInfo struct {
	ID       int64      `json:"id"`
	Name     string     `json:"name"`
	Online   bool       `json:"online"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
}

// ProbeRequest carries unified parameters for master_local or home_tester execution.
type ProbeRequest struct {
	Node         NodeInfo `json:"node"`
	Source       string   `json:"source"`
	TesterID     int64    `json:"tester_id"`
	Threads      int      `json:"threads"`
	PacketSizeMB int      `json:"packet_size_mb"`
	DurationSec  int      `json:"duration_sec"`
	LatencyOnly  bool     `json:"latency_only"`
	TestURL      string   `json:"test_url,omitempty"`
}

// ProbeResult captures measured throughput, trimmed Cloudflare 204 latency, and egress info.
type ProbeResult struct {
	DownMbps         float64 `json:"down_mbps"`
	LatencyMs        int64   `json:"latency_ms"`
	LatencySamplesMs []int64 `json:"latency_samples_ms"`
	Bytes            int64   `json:"bytes"`
	DurationMs       int64   `json:"duration_ms"`
	EgressIP         string  `json:"egress_ip"`
	EgressLocation   string  `json:"egress_location"`
}

// HomeTesterDispatcher dispatches speedtest jobs to reverse-WSS home testers.
type HomeTesterDispatcher interface {
	ListTesters(ctx context.Context) ([]HomeTesterInfo, error)
	IsOnline(testerID int64) bool
	Dispatch(ctx context.Context, testerID int64, req ProbeRequest) (ProbeResult, error)
}

// LocalRunner executes speedtests from master_local (injectable for mihomo or unit tests).
type LocalRunner interface {
	Run(ctx context.Context, req ProbeRequest) (ProbeResult, error)
}

// DiffNode describes a node injected during template diff preview.
type DiffNode struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Server   string `json:"server"`
	Port     int    `json:"port"`
	UUID     string `json:"uuid,omitempty"`
	Password string `json:"password,omitempty"`
	Network  string `json:"network,omitempty"`
	TLS      bool   `json:"tls,omitempty"`
}

// TemplateRenderRequest requests rendering a template with nodes for a target client format.
type TemplateRenderRequest struct {
	TemplateID      int64      `json:"template_id"`
	TemplateContent string     `json:"template_content"`
	Format          string     `json:"format"` // clash | sing-box | surge | loon | quantumult-x
	Nodes           []DiffNode `json:"nodes"`
	SampleCount     int        `json:"sample_count"`
	ContextLines    int        `json:"context_lines"`
}

// RenderSummary reports structural counts of the rendered config.
type RenderSummary struct {
	InjectedNodes   int `json:"injected_nodes"`
	ProxyGroupCount int `json:"proxy_group_count"`
	RuleCount       int `json:"rule_count"`
}

// TemplateRenderer renders a template into final client config text.
type TemplateRenderer interface {
	Render(ctx context.Context, req TemplateRenderRequest) (string, RenderSummary, error)
}

// TemplateSummary lists an existing template from the templates table.
type TemplateSummary struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Source   string `json:"source"`
}

// HistoryPoint represents one persisted measurement for a node's history curve.
type HistoryPoint struct {
	ID               int64     `json:"id"`
	BatchID          string    `json:"batch_id,omitempty"`
	NodeID           int64     `json:"node_id"`
	NodeName         string    `json:"node_name"`
	Source           string    `json:"source"`
	TesterID         int64     `json:"tester_id"`
	Threads          int       `json:"threads"`
	PacketSizeMB     int       `json:"packet_size_mb"`
	DurationSec      int       `json:"duration_sec"`
	LatencyOnly      bool      `json:"latency_only"`
	DownMbps         float64   `json:"down_mbps"`
	LatencyMs        int64     `json:"latency_ms"`
	LatencySamplesMs []int64   `json:"latency_samples_ms"`
	Bytes            int64     `json:"bytes"`
	DurationMs       int64     `json:"duration_ms"`
	EgressIP         string    `json:"egress_ip"`
	EgressLocation   string    `json:"egress_location"`
	Status           string    `json:"status"`
	Error            string    `json:"error,omitempty"`
	TestedBy         string    `json:"tested_by"`
	CreatedAt        time.Time `json:"created_at"`
}

// BatchCreateRequest starts a multi-node speedtest queue job.
type BatchCreateRequest struct {
	NodeIDs      []int64 `json:"node_ids"`
	Source       string  `json:"source"`
	TesterID     int64   `json:"tester_id"`
	Threads      int     `json:"threads"`
	PacketSizeMB int     `json:"packet_size_mb"`
	DurationSec  int     `json:"duration_sec"`
	LatencyOnly  bool    `json:"latency_only"`
	TestURL      string  `json:"test_url"`
}

// BatchItem tracks one node's execution inside a batch job.
type BatchItem struct {
	ID               int64      `json:"id"`
	BatchID          string     `json:"batch_id"`
	NodeID           int64      `json:"node_id"`
	NodeName         string     `json:"node_name"`
	Seq              int        `json:"seq"`
	Status           string     `json:"status"`
	DownMbps         float64    `json:"down_mbps"`
	LatencyMs        int64      `json:"latency_ms"`
	LatencySamplesMs []int64    `json:"latency_samples_ms"`
	Bytes            int64      `json:"bytes"`
	DurationMs       int64      `json:"duration_ms"`
	EgressIP         string     `json:"egress_ip"`
	EgressLocation   string     `json:"egress_location"`
	Error            string     `json:"error,omitempty"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
}

// BatchJob describes a queued/running/finished batch speedtest job.
type BatchJob struct {
	ID              string      `json:"id"`
	Source          string      `json:"source"`
	TesterID        int64       `json:"tester_id"`
	Threads         int         `json:"threads"`
	PacketSizeMB    int         `json:"packet_size_mb"`
	DurationSec     int         `json:"duration_sec"`
	LatencyOnly     bool        `json:"latency_only"`
	TestURL         string      `json:"test_url,omitempty"`
	Status          string      `json:"status"`
	Total           int         `json:"total"`
	Completed       int         `json:"completed"`
	Succeeded       int         `json:"succeeded"`
	Failed          int         `json:"failed"`
	Cancelled       int         `json:"cancelled"`
	CurrentNodeID   int64       `json:"current_node_id"`
	CurrentNodeName string      `json:"current_node_name"`
	CurrentMbps     float64     `json:"current_mbps"`
	ProgressPct     int         `json:"progress_pct"`
	CreatedBy       string      `json:"created_by"`
	CreatedAt       time.Time   `json:"created_at"`
	UpdatedAt       time.Time   `json:"updated_at"`
	FinishedAt      *time.Time  `json:"finished_at,omitempty"`
	Items           []BatchItem `json:"items,omitempty"`
}

// Deps supplies narrow collaborators to Service. Only DB is mandatory.
type Deps struct {
	DB               *sql.DB
	Nodes            NodeProvider
	Testers          HomeTesterDispatcher
	LocalRunner      LocalRunner
	TemplateRenderer TemplateRenderer
	CFProbeURL          string
	AllowPrivateTestURL bool
	Clock               func() time.Time
}

func isValidThread(t int) bool {
	for _, v := range ValidThreads {
		if v == t {
			return true
		}
	}
	return false
}

func isValidPacketSizeMB(mb int) bool {
	for _, v := range ValidPacketSizesMB {
		if v == mb {
			return true
		}
	}
	return false
}
