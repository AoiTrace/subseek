package speedbench

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// TrimmedCloudflareLatency removes the slowest cold-start sample from a Cloudflare 204
// 3-sample burst and returns the mean of the fastest 2 valid samples.
// Returns -1 when no valid non-negative samples exist.
func TrimmedCloudflareLatency(samples []int64) int64 {
	valid := make([]int64, 0, len(samples))
	for _, s := range samples {
		if s >= 0 {
			valid = append(valid, s)
		}
	}
	if len(valid) == 0 {
		return -1
	}
	sort.Slice(valid, func(i, j int) bool { return valid[i] < valid[j] })
	if len(valid) == 1 {
		return valid[0]
	}
	// Keep the fastest 2 samples (drops the slowest cold-start sample when 3 samples are taken).
	keep := 2
	if len(valid) < keep {
		keep = len(valid)
	}
	var sum int64
	for i := 0; i < keep; i++ {
		sum += valid[i]
	}
	return sum / int64(keep)
}

// MeasureCloudflare204 probes the Cloudflare 204 endpoint `samples` times (default 3)
// and computes the cold-start-trimmed average latency along with all raw timings.
func MeasureCloudflare204(ctx context.Context, client *http.Client, probeURL string, samples int, timeout time.Duration) (int64, []int64, error) {
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	if strings.TrimSpace(probeURL) == "" {
		probeURL = DefaultCFProbeURL
	}
	if samples <= 0 {
		samples = DefaultCFSamples
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}

	raw := make([]int64, 0, samples)
	var lastErr error
	for i := 0; i < samples; i++ {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			break
		}
		pCtx, cancel := context.WithTimeout(ctx, timeout)
		req, err := http.NewRequestWithContext(pCtx, http.MethodGet, probeURL, nil)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		start := time.Now()
		resp, err := client.Do(req)
		elapsed := time.Since(start).Milliseconds()
		cancel()
		if err != nil {
			lastErr = err
			raw = append(raw, -1)
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		raw = append(raw, elapsed)
	}

	avg := TrimmedCloudflareLatency(raw)
	if avg < 0 {
		if lastErr == nil {
			lastErr = fmt.Errorf("cloudflare 204 probe failed on %s", probeURL)
		}
		return -1, raw, lastErr
	}
	return avg, raw, nil
}

// DefaultLocalRunner runs HTTP Cloudflare 204 3-sample latency, optional egress IP lookup,
// and timed multi-thread downloads without external dependencies.
// During master wiring, callers can pass a LocalRunner wrapping internal/speedtest.RunNodeTest (mihomo).
type DefaultLocalRunner struct {
	CFProbeURL          string
	EgressIPURL         string
	GeoLookupURL        string
	AllowPrivateTestURL bool
	HTTPClient          *http.Client
}

// Run executes a single node probe.
func (r *DefaultLocalRunner) Run(ctx context.Context, req ProbeRequest) (ProbeResult, error) {
	client := r.HTTPClient
	if client == nil {
		client = newSafeHTTPClient(r.AllowPrivateTestURL, 12*time.Second)
	}
	cfURL := r.CFProbeURL
	if cfURL == "" {
		cfURL = DefaultCFProbeURL
	}
	latAvg, samples, latErr := MeasureCloudflare204(ctx, client, cfURL, DefaultCFSamples, 8*time.Second)

	egressIP, egressLoc := r.lookupEgress(ctx, client)
	res := ProbeResult{
		LatencyMs:        latAvg,
		LatencySamplesMs: samples,
		EgressIP:         egressIP,
		EgressLocation:   egressLoc,
	}
	if req.LatencyOnly {
		if latErr != nil && latAvg < 0 {
			return res, latErr
		}
		return res, nil
	}

	dlURL := strings.TrimSpace(req.TestURL)
	if dlURL == "" {
		dlURL = fmt.Sprintf("%s?bytes=%d", DefaultDownloadURL, int64(req.PacketSizeMB)*1024*1024)
	}
	duration := time.Duration(req.DurationSec) * time.Second
	if duration <= 0 {
		duration = DefaultDurationSec * time.Second
	}
	totalBytes, elapsed, err := downloadMultiThread(ctx, client, dlURL, req.Threads, int64(req.PacketSizeMB)*1024*1024, duration)
	if err != nil && totalBytes == 0 {
		return res, err
	}
	res.Bytes = totalBytes
	res.DurationMs = elapsed.Milliseconds()
	if elapsed > 0 {
		res.DownMbps = float64(totalBytes) * 8 / elapsed.Seconds() / 1e6
	}
	return res, nil
}

func newSafeHTTPClient(allowPrivate bool, timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if allowPrivate {
				return dialer.DialContext(ctx, network, addr)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, ipAddr := range ips {
				if isBlockedSSRFIP(ipAddr.IP) {
					return nil, fmt.Errorf("blocked SSRF destination IP %s", ipAddr.IP.String())
				}
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("no IP addresses resolved for %s", host)
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
		MaxIdleConns:    64,
		IdleConnTimeout: 60 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			return validateTestURL(req.Context(), req.URL.String(), allowPrivate)
		},
	}
}

func (r *DefaultLocalRunner) lookupEgress(ctx context.Context, client *http.Client) (string, string) {
	ipURL := r.EgressIPURL
	if ipURL == "" {
		ipURL = DefaultEgressIPURL
	}
	lCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(lCtx, http.MethodGet, ipURL, nil)
	if err != nil {
		return "", ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", ""
	}
	buf, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil {
		return "", ""
	}
	ip := strings.TrimSpace(string(buf))
	if len(ip) < 3 || len(ip) > 45 {
		return "", ""
	}
	loc := ""
	if r.GeoLookupURL != "" {
		gReq, gErr := http.NewRequestWithContext(lCtx, http.MethodGet, strings.ReplaceAll(r.GeoLookupURL, "{ip}", ip), nil)
		if gErr == nil {
			if gResp, dErr := client.Do(gReq); dErr == nil {
				defer gResp.Body.Close()
				var payload struct {
					Country string `json:"country"`
					City    string `json:"city"`
					ISP     string `json:"isp"`
				}
				if json.NewDecoder(io.LimitReader(gResp.Body, 4096)).Decode(&payload) == nil {
					parts := make([]string, 0, 3)
					for _, p := range []string{payload.Country, payload.City, payload.ISP} {
						if s := strings.TrimSpace(p); s != "" {
							parts = append(parts, s)
						}
					}
					loc = strings.Join(parts, " · ")
				}
			}
		}
	}
	return ip, loc
}

func downloadMultiThread(ctx context.Context, client *http.Client, dlURL string, threads int, packetBytes int64, duration time.Duration) (int64, time.Duration, error) {
	if threads <= 0 {
		threads = DefaultThreads
	}
	dlCtx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()

	var (
		totalBytes atomic.Int64
		wg         sync.WaitGroup
		errMu      sync.Mutex
		firstErr   error
	)
	start := time.Now()
	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 64*1024)
			for dlCtx.Err() == nil {
				req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, dlURL, nil)
				if err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
					return
				}
				req.Header.Set("Accept-Encoding", "identity")
				resp, err := client.Do(req)
				if err != nil {
					if dlCtx.Err() == nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						errMu.Unlock()
					}
					return
				}
				if resp.StatusCode/100 != 2 {
					_ = resp.Body.Close()
					errMu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("download HTTP %d", resp.StatusCode)
					}
					errMu.Unlock()
					return
				}
				var reader io.Reader = resp.Body
				if packetBytes > 0 {
					reader = io.LimitReader(resp.Body, packetBytes)
				}
				n, _ := io.CopyBuffer(io.Discard, reader, buf)
				_ = resp.Body.Close()
				totalBytes.Add(n)
				if n == 0 {
					return
				}
			}
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	total := totalBytes.Load()
	if total > 0 {
		return total, elapsed, nil
	}
	return 0, elapsed, firstErr
}
