// Command loadgen 是 B2 容量演练用的固定速率发压端。
// 只用标准库，不引入依赖：目的是让「计划到达率 / 实发 / 完成 / 漏发」可对账。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type headerFlags []string

func (h *headerFlags) String() string     { return strings.Join(*h, ",") }
func (h *headerFlags) Set(v string) error { *h = append(*h, v); return nil }

type config struct {
	URL         string
	Rate        float64
	Duration    time.Duration
	Concurrency int
	Timeout     time.Duration
	Headers     []string
}

type summary struct {
	URL       string  `json:"url"`
	Planned   int     `json:"planned"`
	Sent      int     `json:"sent"`
	Dropped   int     `json:"dropped"`
	Completed int     `json:"completed"`
	OK        int     `json:"ok"`
	Failed    int     `json:"failed"`
	Timeouts  int     `json:"timeouts"`
	RPS       float64 `json:"actual_rps"`
	P50Ms     float64 `json:"p50_ms"`
	P95Ms     float64 `json:"p95_ms"`
	P99Ms     float64 `json:"p99_ms"`
	MaxMs     float64 `json:"max_ms"`
}

func main() {
	var cfg config
	var headers headerFlags
	flag.StringVar(&cfg.URL, "url", "", "目标 URL（必填）")
	flag.Float64Var(&cfg.Rate, "rate", 50, "计划到达率（请求/秒）")
	flag.DurationVar(&cfg.Duration, "duration", 30*time.Second, "压测时长")
	flag.IntVar(&cfg.Concurrency, "concurrency", 16, "并发 worker 数")
	flag.DurationVar(&cfg.Timeout, "timeout", 2*time.Second, "单请求超时")
	flag.Var(&headers, "header", "附加请求头，可重复，形如 'Authorization: Bearer x'")
	flag.Parse()
	cfg.Headers = headers

	s, err := run(cfg, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loadgen:", err)
		os.Exit(1)
	}
	if s.Dropped > 0 {
		fmt.Fprintf(os.Stderr, "loadgen: 漏发 %d/%d，发压端未能维持计划速率\n", s.Dropped, s.Planned)
		os.Exit(1)
	}
}

func run(cfg config, w io.Writer) (*summary, error) {
	if cfg.URL == "" {
		return nil, errors.New("-url 必填")
	}
	if cfg.Rate <= 0 || cfg.Duration <= 0 || cfg.Concurrency <= 0 || cfg.Timeout <= 0 {
		return nil, errors.New("rate/duration/concurrency/timeout 必须为正")
	}
	planned := int(cfg.Rate * cfg.Duration.Seconds())
	if planned == 0 {
		planned = 1
	}

	client := &http.Client{
		Timeout: cfg.Timeout,
		Transport: &http.Transport{
			MaxIdleConns:        cfg.Concurrency * 2,
			MaxIdleConnsPerHost: cfg.Concurrency * 2,
			DisableCompression:  true,
		},
	}

	type result struct {
		d   time.Duration
		cls int // 0 ok, 1 failed, 2 timeout
	}
	results := make([]result, 0, planned)
	var mu sync.Mutex

	jobs := make(chan struct{}, cfg.Concurrency*2)
	var wg sync.WaitGroup
	for i := 0; i < cfg.Concurrency; i++ {
		wg.Go(func() {
			defer func() {
				if recover() != nil {
					mu.Lock()
					results = append(results, result{0, 1})
					mu.Unlock()
				}
			}()
			for range jobs {
				start := time.Now()
				ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.URL, nil)
				if err != nil {
					cancel()
					mu.Lock()
					results = append(results, result{time.Since(start), 1})
					mu.Unlock()
					continue
				}
				for _, h := range cfg.Headers {
					k, v, ok := strings.Cut(h, ":")
					if !ok {
						continue
					}
					req.Header.Set(strings.TrimSpace(k), strings.TrimSpace(v))
				}
				resp, err := client.Do(req)
				d := time.Since(start)
				cls := 0
				switch {
				case err != nil:
					var ne net.Error
					if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
						cls = 2
					} else {
						cls = 1
					}
				default:
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode < 200 || resp.StatusCode >= 400 {
						cls = 1
					}
				}
				cancel()
				mu.Lock()
				results = append(results, result{d, cls})
				mu.Unlock()
			}
		})
	}

	interval := time.Duration(float64(time.Second) / cfg.Rate)
	if interval <= 0 {
		interval = time.Nanosecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	started := time.Now()
	sent := 0
	for i := 0; i < planned; i++ {
		<-ticker.C
		select {
		case jobs <- struct{}{}:
			sent++
		default:
			// 发压端自身跟不上：计入漏发，不伪装成已送达。
		}
	}
	close(jobs)
	wg.Wait()
	elapsed := time.Since(started)

	s := &summary{URL: cfg.URL, Planned: planned, Sent: sent, Dropped: planned - sent, Completed: len(results)}
	lat := make([]time.Duration, 0, len(results))
	for _, r := range results {
		switch r.cls {
		case 0:
			s.OK++
		case 1:
			s.Failed++
		case 2:
			s.Timeouts++
		}
		lat = append(lat, r.d)
	}
	if elapsed > 0 {
		s.RPS = float64(s.Completed) / elapsed.Seconds()
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	s.P50Ms = pct(lat, 0.50)
	s.P95Ms = pct(lat, 0.95)
	s.P99Ms = pct(lat, 0.99)
	if len(lat) > 0 {
		s.MaxMs = float64(lat[len(lat)-1].Microseconds()) / 1000
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return s, nil
}

func pct(sorted []time.Duration, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return float64(sorted[idx].Microseconds()) / 1000
}
