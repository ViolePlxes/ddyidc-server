// Command aiload 压测 AI 网关的 /v1/chat/completions（OpenAI 兼容）。
//
// 用法：
//
//	aiload -base http://127.0.0.1:8080 -key sk-ddy-xxxx -model gpt-4o-mini -n 1000 -c 50
//
// 输出：成功/失败数、RPS、首字节延迟（TTFT）p50/p95/p99、总耗时 p95、平均响应字节。
// 只做只读压测：不创建/删除任何资源；每次请求消耗客户额度，请用测试账户。
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type result struct {
	ttft   time.Duration
	total  time.Duration
	bytes  int64
	status int
	err    error
}

func main() {
	base := flag.String("base", "http://127.0.0.1:8080", "服务地址（不带 /v1）")
	key := flag.String("key", os.Getenv("AI_LOAD_KEY"), "客户 API Key（默认取 AI_LOAD_KEY）")
	model := flag.String("model", "gpt-4o-mini", "客户视角模型名")
	total := flag.Int("n", 100, "总请求数")
	concurrency := flag.Int("c", 10, "并发数")
	maxTokens := flag.Int("max-tokens", 0, "max_tokens，0 表示不传")
	stream := flag.Bool("stream", true, "是否流式")
	timeout := flag.Duration("timeout", 120*time.Second, "单请求超时")
	flag.Parse()

	if *key == "" {
		fmt.Fprintln(os.Stderr, "missing -key or AI_LOAD_KEY")
		os.Exit(2)
	}
	if *total <= 0 || *concurrency <= 0 || *concurrency > *total {
		fmt.Fprintln(os.Stderr, "invalid -n/-c")
		os.Exit(2)
	}

	client := &http.Client{Timeout: *timeout, Transport: &http.Transport{
		MaxIdleConns:        *concurrency * 2,
		MaxIdleConnsPerHost: *concurrency * 2,
		MaxConnsPerHost:     *concurrency * 2,
		IdleConnTimeout:     90 * time.Second,
	}}
	jobs := make(chan int)
	results := make([]result, 0, *total)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var completed atomic.Int64

	started := time.Now()
	for worker := 0; worker < *concurrency; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				item := call(client, *base, *key, *model, *maxTokens, *stream)
				mu.Lock()
				results = append(results, item)
				mu.Unlock()
				completed.Add(1)
			}
		}()
	}
	for index := 0; index < *total; index++ {
		jobs <- index
	}
	close(jobs)
	wg.Wait()
	elapsed := time.Since(started)

	var ok, failed int
	var ttft, totals []time.Duration
	var bytesTotal int64
	statusCount := map[int]int{}
	for _, item := range results {
		if item.err != nil || item.status >= 400 {
			failed++
			if item.status > 0 {
				statusCount[item.status]++
			} else {
				statusCount[0]++
			}
			continue
		}
		ok++
		ttft = append(ttft, item.ttft)
		totals = append(totals, item.total)
		bytesTotal += item.bytes
	}
	report := map[string]any{
		"total":       *total,
		"ok":          ok,
		"failed":      failed,
		"statusCount": statusCount,
		"concurrency": *concurrency,
		"stream":      *stream,
		"elapsedSec":  round(elapsed.Seconds()),
		"rps":         round(float64(*total) / elapsed.Seconds()),
		"ttftMs":      percentiles(ttft),
		"totalMs":     percentiles(totals),
		"avgBytes":    avgBytes(bytesTotal, ok),
	}
	encoded, _ := json.MarshalIndent(report, "", "  ")
	fmt.Println(string(encoded))
	if failed > 0 {
		os.Exit(1)
	}
}

func call(client *http.Client, base, key, model string, maxTokens int, stream bool) result {
	payload := map[string]any{
		"model":    model,
		"stream":   stream,
		"messages": []map[string]string{{"role": "user", "content": "ping"}},
	}
	if maxTokens > 0 {
		payload["max_tokens"] = maxTokens
	}
	body, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(base, "/")+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return result{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return result{err: err}
	}
	defer resp.Body.Close()
	first := time.Since(started)
	var read int64
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		read += int64(len(scanner.Bytes()))
	}
	if err := scanner.Err(); err != nil && resp.StatusCode < 400 {
		return result{err: err, status: resp.StatusCode}
	}
	return result{ttft: first, total: time.Since(started), bytes: read, status: resp.StatusCode}
}

func percentiles(values []time.Duration) map[string]float64 {
	if len(values) == 0 {
		return map[string]float64{"p50": 0, "p95": 0, "p99": 0}
	}
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	pick := func(percent float64) float64 {
		index := int(float64(len(values)-1) * percent)
		return round(float64(values[index].Milliseconds()))
	}
	return map[string]float64{"p50": pick(0.50), "p95": pick(0.95), "p99": pick(0.99)}
}

func avgBytes(total int64, count int) int64 {
	if count == 0 {
		return 0
	}
	return total / int64(count)
}

func round(value float64) float64 {
	return float64(int64(value*100+0.5)) / 100
}
