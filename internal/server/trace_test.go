package server_test

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	otelcodes "go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/metadata"

	"tradematching/internal/server"
)

const rootSpan = "trade.request"

// processingSpans 是核心處理一段訂單產生的階段 span。
var processingSpans = []string{"queue", "match", "deliver"}

// TestTrace 驗證 F261229627-AC001、F261229627-AC002、F261229627-AC003、
// F261229627-AC004、F261229627-AC007。
func TestTrace(t *testing.T) {
	t.Run("F261229627-AC001 每則請求各有一條包含階段的追蹤", testTraceStages)
	t.Run("F261229627-AC002 客戶端讀取太慢時包含暫停的階段", testTraceBackpressure)
	t.Run("F261229627-AC003 連結到客戶端的追蹤", testTraceLink)
	t.Run("F261229627-AC004 串流中斷時追蹤仍然完整", testTraceInterrupted)
	t.Run("F261229627-AC007 分成很多段的請求只保留前面的階段", testTraceTruncated)
	t.Run("未被取樣的請求沒有追蹤但仍有慢請求記錄", testTraceUnsampled)
}

// spanCounter 計算開始與結束的 span 數。
type spanCounter struct{ started, ended atomic.Int64 }

func (c *spanCounter) OnStart(context.Context, sdktrace.ReadWriteSpan) { c.started.Add(1) }
func (c *spanCounter) OnEnd(sdktrace.ReadOnlySpan)                     { c.ended.Add(1) }
func (c *spanCounter) Shutdown(context.Context) error                  { return nil }
func (c *spanCounter) ForceFlush(context.Context) error                { return nil }

// spanContexts 記下各訊息寫入時 ctx 帶有的 span。
type spanContexts struct {
	mu    sync.Mutex
	found map[string][]trace.SpanContext
}

func (c *spanContexts) of(message string) []trace.SpanContext {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.found[message])
}

type contextHandler struct {
	slog.Handler
	contexts *spanContexts
}

func (h contextHandler) Handle(ctx context.Context, record slog.Record) error {
	h.contexts.mu.Lock()
	h.contexts.found[record.Message] = append(h.contexts.found[record.Message], trace.SpanContextFromContext(ctx))
	h.contexts.mu.Unlock()
	return h.Handler.Handle(ctx, record)
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

// tracing 是一組開啟追蹤的設定與收集到的結果。
type tracing struct {
	exporter *tracetest.InMemoryExporter
	counter  *spanCounter
	recorder *logRecorder
	contexts *spanContexts
	config   server.Config
}

func newTracing(t *testing.T, sampler sdktrace.Sampler) *tracing {
	t.Helper()
	tc := &tracing{
		exporter: tracetest.NewInMemoryExporter(),
		counter:  &spanCounter{},
		recorder: &logRecorder{},
		contexts: &spanContexts{found: map[string][]trace.SpanContext{}},
	}
	provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(sampler),
		sdktrace.WithSyncer(tc.exporter), sdktrace.WithSpanProcessor(tc.counter))
	t.Cleanup(func() { provider.Shutdown(context.Background()) })
	tc.config = server.Config{
		Logger:  slog.New(contextHandler{tc.recorder.debugLogger().Handler(), tc.contexts}),
		Observe: &server.ObserveConfig{SlowRequest: time.Nanosecond, Tracer: provider.Tracer("test")},
	}
	return tc
}

// roots 等到根 span 達到 n 個。階段 span 須在根 span 之前結束。
func (tc *tracing) roots(t *testing.T, n int) tracetest.SpanStubs {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var roots tracetest.SpanStubs
		for _, span := range tc.exporter.GetSpans() {
			if span.Name == rootSpan {
				roots = append(roots, span)
			}
		}
		if len(roots) >= n {
			return roots
		}
		if time.Now().After(deadline) {
			t.Fatalf("根 span %d 個，want %d", len(roots), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// stages 回傳 root 底下依名稱分組的階段 span，並斷言父子關係與時間範圍。
func (tc *tracing) stages(t *testing.T, root tracetest.SpanStub) map[string]tracetest.SpanStubs {
	t.Helper()
	stages := map[string]tracetest.SpanStubs{}
	for _, span := range tc.exporter.GetSpans() {
		if span.SpanContext.TraceID() != root.SpanContext.TraceID() || span.Name == rootSpan {
			continue
		}
		if span.Parent.SpanID() != root.SpanContext.SpanID() {
			t.Fatalf("%s 的父 span 不是根 span", span.Name)
		}
		if span.StartTime.Before(root.StartTime) || span.EndTime.After(root.EndTime) || span.EndTime.Before(span.StartTime) {
			t.Fatalf("%s 的時間 %v～%v 超出根 span %v～%v",
				span.Name, span.StartTime, span.EndTime, root.StartTime, root.EndTime)
		}
		stages[span.Name] = append(stages[span.Name], span)
	}
	return stages
}

func spanAttrs(span tracetest.SpanStub) map[string]any {
	attrs := map[string]any{}
	for _, kv := range span.Attributes {
		attrs[string(kv.Key)] = kv.Value.AsInterface()
	}
	return attrs
}

func testTraceStages(t *testing.T) {
	tc := newTracing(t, sdktrace.AlwaysSample())
	s, _ := startWith(t, tc.config)
	tr := s.trader(t)
	tr.send(command(901, btc, sell, 7700, 33))
	tr.take(1)
	tc.roots(t, 1)
	tr.send(command(902, btc, buy, 7700, 33))
	tr.take(3)

	roots := tc.roots(t, 2)
	if roots[0].SpanContext.TraceID() == roots[1].SpanContext.TraceID() {
		t.Fatal("兩則請求的追蹤編號相同")
	}
	for i, root := range roots {
		if root.Parent.IsValid() || root.Status.Code == otelcodes.Error || len(root.Links) != 0 {
			t.Fatalf("根 span 不符：%+v", root)
		}
		stages := tc.stages(t, root)
		want := []string{"validate", "queue", "match", "deliver", "send"}
		if len(stages) != len(want) {
			t.Fatalf("階段 %v，want %v", stages, want)
		}
		for _, name := range want {
			if len(stages[name]) != 1 {
				t.Fatalf("%s span %d 個，want 1", name, len(stages[name]))
			}
		}
		for _, name := range processingSpans {
			attrs := spanAttrs(stages[name][0])
			if len(attrs) != 1 || attrs["symbol"] != btc {
				t.Fatalf("%s 的屬性 %v，want symbol=%s", name, attrs, btc)
			}
		}
		for _, name := range []string{"validate", "send"} {
			if attrs := spanAttrs(stages[name][0]); len(attrs) != 0 {
				t.Fatalf("%s 不應有屬性：%v", name, attrs)
			}
		}
		attrs := spanAttrs(root)
		symbols, _ := attrs["symbols"].([]string)
		if len(attrs) != 5 || attrs["stream"] != int64(1) || !slices.Equal(symbols, []string{btc}) ||
			attrs["commands"] != int64(1) || attrs["rejected"] != int64(0) || attrs["trades"] != int64(i) {
			t.Fatalf("根 span 的屬性不符：%v", attrs)
		}
	}

	// 請求記錄帶有該請求的 span。
	tc.recorder.await(t, logRequest, 2)
	for _, message := range []string{logRequest, logSlow} {
		contexts := tc.contexts.of(message)
		if len(contexts) == 0 || !contexts[0].Equal(roots[0].SpanContext) {
			t.Fatalf("「%s」的 span %v，want %v", message, contexts, roots[0].SpanContext)
		}
	}
}

func testTraceBackpressure(t *testing.T) {
	const (
		orders  = 50_000
		blocked = 600 * time.Millisecond
	)
	tc := newTracing(t, sdktrace.AlwaysSample())
	tc.config.MaxPendingReports = pendingLimit
	c, _ := newFakeCase(t, tc.config)

	started := time.Now()
	c.send(orderBatch(1, orders, btc, buy, 2, 1)...)
	first := c.awaitSend()
	tc.recorder.await(t, logPaused, 1)
	c.running(blocked)
	c.releaseSend()
	c.drain(orders - len(first))
	root := tc.roots(t, 1)[0]
	elapsed := time.Since(started)

	waits := tc.stages(t, root)["backpressure"]
	if len(waits) == 0 {
		t.Fatal("沒有 backpressure span")
	}
	var total time.Duration
	for _, span := range waits {
		total += span.EndTime.Sub(span.StartTime)
	}
	if longest := waits[0].EndTime.Sub(waits[0].StartTime); longest < blocked || total > elapsed {
		t.Fatalf("第一段暫停 %v、合計 %v，want 至少 %v 且合計不超過 %v", longest, total, blocked, elapsed)
	}
	if paused := tc.contexts.of(logPaused); !paused[0].Equal(root.SpanContext) {
		t.Fatalf("暫停記錄的 span %v，want %v", paused[0], root.SpanContext)
	}
}

func testTraceLink(t *testing.T) {
	const traceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	tc := newTracing(t, sdktrace.AlwaysSample())
	s, _ := startWith(t, tc.config)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	t.Cleanup(cancel)
	stream, err := s.client.Trade(metadata.AppendToOutgoingContext(ctx, "traceparent", traceparent))
	if err != nil {
		t.Fatal(err)
	}
	tr := &trader{t: t, stream: stream, cancel: cancel}
	tr.place(btc, buy, minPrice, 1)

	root := tc.roots(t, 1)[0]
	const client = "4bf92f3577b34da6a3ce929d0e0e4736"
	if root.SpanContext.TraceID().String() == client || root.Parent.IsValid() {
		t.Fatalf("根 span 不應沿用客戶端的追蹤：%+v", root)
	}
	if len(root.Links) != 1 || root.Links[0].SpanContext.TraceID().String() != client ||
		root.Links[0].SpanContext.SpanID().String() != "00f067aa0ba902b7" {
		t.Fatalf("根 span 的連結 %+v，want 客戶端的追蹤", root.Links)
	}
}

func testTraceInterrupted(t *testing.T) {
	const orders = 50_000
	// check 斷言被中斷請求的 span 都已結束且根 span 為錯誤。呼叫時 Trade 已返回。
	check := func(t *testing.T, tc *tracing, commands int64) {
		t.Helper()
		if started, ended := tc.counter.started.Load(), tc.counter.ended.Load(); started == 0 || started != ended {
			t.Fatalf("開始 %d 個 span、結束 %d 個", started, ended)
		}
		for _, root := range tc.roots(t, 1) {
			if spanAttrs(root)["commands"] != commands {
				continue
			}
			if root.Status.Code != otelcodes.Error {
				t.Fatalf("根 span 狀態 %v，want Error", root.Status)
			}
			tc.stages(t, root)
			return
		}
		t.Fatalf("沒有指令數 %d 的根 span", commands)
	}

	t.Run("停止讀取滿期限", func(t *testing.T) {
		tc := newTracing(t, sdktrace.AlwaysSample())
		tc.config.MaxPendingReports, tc.config.StallTimeout = pendingLimit, 200*time.Millisecond
		c, _ := newFakeCase(t, tc.config)

		c.send(orderBatch(1, orders, btc, buy, 2, 1)...)
		interrupted(t, c, tc.recorder, "客戶端停止讀取回報")
		check(t, tc, orders)
		// 導致中斷的那次暫停也要有 span，長度涵蓋停止讀取的期限。
		waits := tc.stages(t, tc.roots(t, 1)[0])["backpressure"]
		if len(waits) != 1 || waits[0].EndTime.Sub(waits[0].StartTime) < 150*time.Millisecond {
			t.Fatalf("backpressure span %+v，want 1 個且至少 150ms", waits)
		}
	})

	t.Run("待送回報超過上限", func(t *testing.T) {
		const sells = 6000
		tc := newTracing(t, sdktrace.AlwaysSample())
		tc.config.MaxPendingReports = pendingLimit
		c, _ := newFakeCase(t, tc.config)

		c.send(orderBatch(1, sells, btc, sell, 100, 1)...)
		c.awaitSend()
		c.running(100 * time.Millisecond)
		c.produce(pendingLimit - sells + 1)
		interrupted(t, c, tc.recorder, "待送回報超過上限")
		check(t, tc, sells)
	})

	t.Run("等待額度時客戶端取消", func(t *testing.T) {
		tc := newTracing(t, sdktrace.AlwaysSample())
		tc.config.MaxPendingReports, tc.config.StallTimeout = pendingLimit, time.Minute
		c, cancel := newFakeCase(t, tc.config)

		c.send(orderBatch(1, orders, btc, buy, 2, 1)...)
		c.awaitSend()
		tc.recorder.await(t, logPaused, 1)
		cancel()
		select {
		case <-c.done:
		case <-time.After(timeout):
			t.Fatal("取消後 Trade 沒有返回")
		}
		check(t, tc, orders)
	})
}

func testTraceTruncated(t *testing.T) {
	const (
		orders = 2000
		limit  = 100
		kept   = 32
	)
	tc := newTracing(t, sdktrace.AlwaysSample())
	tc.config.MaxPendingReports = limit
	c, _ := newFakeCase(t, tc.config)

	c.send(orderBatch(1, orders, btc, sell, 100, 1)...)
	c.drain(orders)
	tc.roots(t, 1)
	// 每張買單產生受理與雙方的成交回報。
	c.send(orderBatch(orders+1, orders, btc, buy, 100, 1)...)
	c.drain(3 * orders)

	root := tc.roots(t, 2)[1]
	stages := tc.stages(t, root)
	for _, name := range processingSpans {
		if len(stages[name]) != kept {
			t.Fatalf("%s span %d 個，want %d", name, len(stages[name]), kept)
		}
	}
	if waits := len(stages["backpressure"]); waits == 0 || waits > kept {
		t.Fatalf("backpressure span %d 個，want 1 到 %d", waits, kept)
	}
	attrs := spanAttrs(root)
	if attrs["truncated"] != true || attrs["trades"] != int64(orders) {
		t.Fatalf("根 span 的屬性不符：%v", attrs)
	}

	record := tc.recorder.await(t, logRequest, 2)[1]
	checkCounts(t, record, orders, 0, orders)
	for _, name := range processingSpans {
		var spans time.Duration
		for _, span := range stages[name] {
			spans += span.EndTime.Sub(span.StartTime)
		}
		if total := duration(t, record, name); total <= spans {
			t.Fatalf("記錄的 %s %v，want 多於保留段落的合計 %v", name, total, spans)
		}
	}
}

func testTraceUnsampled(t *testing.T) {
	tc := newTracing(t, sdktrace.NeverSample())
	s, _ := startWith(t, tc.config)
	s.trader(t).place(btc, buy, minPrice, 1)

	tc.recorder.await(t, logSlow, 1)
	if spans := tc.exporter.GetSpans(); len(spans) != 0 {
		t.Fatalf("未取樣時不應有 span：%v", spans)
	}
	for _, message := range []string{logRequest, logSlow} {
		if contexts := tc.contexts.of(message); len(contexts) != 1 || contexts[0].IsValid() {
			t.Fatalf("「%s」不應帶有 span：%v", message, contexts)
		}
	}
}
