// Package observability_test 檢查本機觀測環境的設定與儀表板，不需要 Docker 與網路。
package observability_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
	"tradematching/internal/server"
	"tradematching/internal/telemetry"
)

const (
	deployDir = "../../deploy/observability"
	// provisioning 是映像檔內 Grafana 讀取自動載入設定的目錄。
	provisioning = "/otel-lgtm/grafana/conf/provisioning/dashboards/"
	timeout      = 10 * time.Second
)

// TestCompose 驗證 F261229490-AC001。
func TestCompose(t *testing.T) {
	lines := yamlLines(t, filepath.Join(deployDir, "compose.yaml"))

	t.Run("F261229490-AC001 映像檔版本固定", func(t *testing.T) {
		images := yamlValues(lines, "image")
		if len(images) != 1 || !regexp.MustCompile(`^grafana/otel-lgtm:\d+\.\d+\.\d+$`).MatchString(images[0]) {
			t.Errorf("映像檔 %q，want 一個指定明確版本的 grafana/otel-lgtm", images)
		}
	})

	t.Run("F261229490-AC001 連接埠只對本機開放", func(t *testing.T) {
		ports := yamlList(lines, "ports")
		slices.Sort(ports)
		want := []string{"127.0.0.1:3000:3000", "127.0.0.1:4317:4317"}
		if !slices.Equal(ports, want) {
			t.Errorf("連接埠 %q，want %q", ports, want)
		}
		// host 網路會讓 ports 的限制失效。
		if mode := yamlValues(lines, "network_mode"); len(mode) != 0 {
			t.Errorf("不可指定 network_mode：%q", mode)
		}
	})

	t.Run("F261229490-AC001 自動載入專案內的儀表板", func(t *testing.T) {
		sources := map[string]string{} // 掛載目的地對應專案內的檔案
		for _, volume := range yamlList(lines, "volumes") {
			parts := strings.Split(volume, ":")
			if len(parts) != 3 || !strings.HasPrefix(parts[0], "./") || parts[2] != "ro" {
				t.Errorf("掛載 %q，want 唯讀掛載專案內的檔案", volume)
				continue
			}
			source := filepath.Join(deployDir, parts[0])
			if info, err := os.Stat(source); err != nil || !info.Mode().IsRegular() {
				t.Errorf("掛載的來源 %s 不是存在的檔案：%v", parts[0], err)
			}
			sources[parts[1]] = source
		}

		provider := sources[provisioning+"custom.yaml"]
		dashboard := provisioning + "custom/matching.json"
		if provider == "" || sources[dashboard] != filepath.Join(deployDir, "matching.json") {
			t.Fatalf("掛載 %v，want provider 設定與 matching.json", sources)
		}
		settings := yamlLines(t, provider)
		for key, want := range map[string]string{"apiVersion": "1", "type": "file", "path": path.Dir(dashboard)} {
			if got := yamlValues(settings, key); !slices.Equal(got, []string{want}) {
				t.Errorf("provider 的 %s 為 %q，want %q", key, got, want)
			}
		}
	})
}

// yamlLines 讀取 YAML 的各行，去掉註解與空行。只支援本專案用到的區塊格式，不另外引入解析套件。
func yamlLines(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	comment := regexp.MustCompile(`(^|\s)#.*$`)
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimRight(comment.ReplaceAllString(line, ""), " \r"); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// yamlValues 回傳所有同一行帶有值的 key。
func yamlValues(lines []string, key string) []string {
	var values []string
	for _, line := range lines {
		text := strings.TrimPrefix(strings.TrimSpace(line), "- ")
		if value, ok := strings.CutPrefix(text, key+":"); ok && value != "" {
			values = append(values, unquote(value))
		}
	}
	return values
}

// yamlList 回傳 key 底下以「- 」列出的項目。
func yamlList(lines []string, key string) []string {
	indent := func(line string) int { return len(line) - len(strings.TrimLeft(line, " ")) }
	var items []string
	for i, line := range lines {
		if strings.TrimSpace(line) != key+":" {
			continue
		}
		for _, next := range lines[i+1:] {
			item, ok := strings.CutPrefix(strings.TrimSpace(next), "- ")
			if !ok || indent(next) < indent(line) {
				break
			}
			items = append(items, unquote(item))
		}
	}
	return items
}

func unquote(value string) string {
	return strings.Trim(strings.TrimSpace(value), `"'`)
}

type datasource struct {
	Type string `json:"type"`
	UID  string `json:"uid"`
}

type target struct {
	Expr   string `json:"expr"`
	Legend string `json:"legendFormat"`
}

type panel struct {
	Title      string     `json:"title"`
	Type       string     `json:"type"`
	Datasource datasource `json:"datasource"`
	Targets    []target   `json:"targets"`
	Panels     []panel    `json:"panels"`
}

type dashboard struct {
	Panels     []panel `json:"panels"`
	Templating struct {
		List []struct {
			Name  string `json:"name"`
			Type  string `json:"type"`
			Query any    `json:"query"`
		} `json:"list"`
	} `json:"templating"`
}

// loadDashboard 讀取儀表板，回傳內容與所有圖表（含列內的圖表）。
func loadDashboard(t *testing.T) (dashboard, []panel) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(deployDir, "matching.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d dashboard
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	var panels []panel
	var walk func([]panel)
	walk = func(list []panel) {
		for _, p := range list {
			if p.Type != "row" {
				panels = append(panels, p)
			}
			walk(p.Panels)
		}
	}
	walk(d.Panels)
	return d, panels
}

// TestDashboard 驗證 F261229490-AC002。
func TestDashboard(t *testing.T) {
	d, panels := loadDashboard(t)

	hasVariable := false
	for _, v := range d.Templating.List {
		hasVariable = hasVariable || v.Name == "datasource" && v.Type == "datasource" && v.Query == "prometheus"
	}
	if !hasVariable {
		t.Error("缺少 prometheus 資料來源的範本變數 datasource")
	}
	for _, p := range panels {
		if p.Title == "" || p.Type != "timeseries" || p.Datasource.UID != "${datasource}" {
			t.Errorf("圖表 %q（%s）要有標題、是時間序列且使用 ${datasource}：%q", p.Title, p.Type, p.Datasource.UID)
		}
	}

	// shows 確認有圖表的查詢同時符合所有樣式。
	shows := func(t *testing.T, patterns ...string) {
		t.Helper()
		for _, p := range panels {
			for _, q := range p.Targets {
				if !slices.ContainsFunc(patterns, func(pattern string) bool {
					return !regexp.MustCompile(pattern).MatchString(q.Expr)
				}) {
					return
				}
			}
		}
		t.Errorf("沒有圖表的查詢符合 %q", patterns)
	}
	percentiles := func(t *testing.T, metric, by string) {
		t.Helper()
		for _, q := range []string{`0\.50?`, `0\.95`, `0\.99`} {
			shows(t,
				`^histogram_quantile\(\s*`+q+`\s*,`,
				`sum by \(`+by+`\)`,
				`rate\(`+metric+`(\{[^}]*\})?\[\$__rate_interval\]\)`)
		}
	}
	grouped := func(t *testing.T, label, selector string) {
		t.Helper()
		shows(t, `sum by \(`+label+`\)`, selector)
	}

	t.Run("F261229490-AC002 各階段的 p50、p95 與 p99", func(t *testing.T) {
		percentiles(t, "matching_phase_duration_seconds_bucket", `(le, ?phase|phase, ?le)`)
	})
	t.Run("F261229490-AC002 請求總耗時", func(t *testing.T) {
		percentiles(t, "matching_request_duration_seconds_bucket", `le`)
	})
	t.Run("F261229490-AC002 各交易對的成交速率", func(t *testing.T) {
		grouped(t, "symbol", `rate\(matching_trades_total\[\$__rate_interval\]\)`)
	})
	t.Run("F261229490-AC002 各交易對的佇列長度", func(t *testing.T) {
		grouped(t, "symbol", `matching_queue_length`)
	})
	t.Run("F261229490-AC002 各原因的拒絕數", func(t *testing.T) {
		grouped(t, "reason", `(rate|increase)\(matching_rejections_total\[\$__rate_interval\]\)`)
	})
}

// TestDashboardMetrics 驗證 F261229490-AC003。
func TestDashboardMetrics(t *testing.T) {
	// Given 服務開啟觀測，並已處理成交、撤單與被拒絕的指令
	exported := exportedMetrics(t)

	// When 比對儀表板的查詢與服務實際匯出的指標
	_, panels := loadDashboard(t)
	queries := 0
	for _, p := range panels {
		for _, q := range p.Targets {
			queries++
			metrics, labels := parseQuery(q)
			if len(metrics) == 0 {
				t.Errorf("圖表 %q 的查詢沒有指標：%q", p.Title, q.Expr)
			}
			for _, name := range metrics {
				// Then 查詢用到的每個指標名稱都由服務匯出
				attributes, ok := exported[name]
				if !ok {
					t.Errorf("圖表 %q 查詢的指標 %s 沒有由服務匯出", p.Title, name)
					continue
				}
				// And 查詢用到的每個屬性都存在於對應的指標
				for _, label := range labels {
					if !attributes[label] {
						t.Errorf("圖表 %q 查詢的屬性 %s 不存在於指標 %s", p.Title, label, name)
					}
				}
			}
		}
	}
	if queries == 0 {
		t.Error("儀表板沒有任何查詢")
	}
}

var (
	selectorPattern = regexp.MustCompile(`\{([^}]*)\}`)
	matcherPattern  = regexp.MustCompile(`([a-zA-Z_]\w*)\s*(=~|!~|!=|=)`)
	groupPattern    = regexp.MustCompile(`\b(by|without|on|ignoring|group_left|group_right)\s*\(([^)]*)\)`)
	legendPattern   = regexp.MustCompile(`\{\{\s*([a-zA-Z_]\w*)\s*\}\}`)
	rangePattern    = regexp.MustCompile(`\[[^\]]*\]`)
	// 後面接「(」的是函式。
	identifierPattern = regexp.MustCompile(`\b([a-zA-Z_:][\w:]*)\b(\s*\()?`)
)

// parseQuery 取出查詢使用的指標名稱，以及選取條件、分組與圖例使用的屬性。
func parseQuery(q target) (metrics, labels []string) {
	for _, selector := range selectorPattern.FindAllStringSubmatch(q.Expr, -1) {
		for _, matcher := range matcherPattern.FindAllStringSubmatch(selector[1], -1) {
			labels = append(labels, matcher[1])
		}
	}
	rest := selectorPattern.ReplaceAllString(q.Expr, "")
	for _, group := range groupPattern.FindAllStringSubmatch(rest, -1) {
		for _, label := range strings.Split(group[2], ",") {
			if label = strings.TrimSpace(label); label != "" {
				labels = append(labels, label)
			}
		}
	}
	for _, legend := range legendPattern.FindAllStringSubmatch(q.Legend, -1) {
		labels = append(labels, legend[1])
	}
	rest = rangePattern.ReplaceAllString(groupPattern.ReplaceAllString(rest, " "), "")
	operators := []string{"and", "or", "unless", "bool", "offset"}
	for _, identifier := range identifierPattern.FindAllStringSubmatch(rest, -1) {
		if identifier[2] == "" && !slices.Contains(operators, identifier[1]) {
			metrics = append(metrics, identifier[1])
		}
	}
	return metrics, labels
}

// exportedMetrics 以真實的 gRPC 串流執行開啟觀測的服務，回傳匯出的指標在 Prometheus
// 中的名稱與各自的屬性。
func exportedMetrics(t *testing.T) map[string]map[string]bool {
	t.Helper()
	const symbol = "BTC-USDT"
	symbols := []string{symbol}
	engine, err := matching.NewEngine(symbols)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { provider.Shutdown(context.Background()) })
	metrics, err := telemetry.NewMetrics(provider, symbols, engine.QueueLength)
	if err != nil {
		t.Fatal(err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// 串流處理函式返回時指標已記錄完畢。
	ended := make(chan struct{}, 1)
	grpcServer := grpc.NewServer(grpc.StreamInterceptor(
		func(srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			defer func() { ended <- struct{}{} }()
			return handler(srv, stream)
		}))
	matchingv1.RegisterMatchingServiceServer(grpcServer,
		server.New(engine, server.Config{Observe: &server.ObserveConfig{Metrics: metrics}}))
	go grpcServer.Serve(listener)
	t.Cleanup(grpcServer.Stop)

	connection, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	stream, err := matchingv1.NewMatchingServiceClient(connection).Trade(ctx)
	if err != nil {
		t.Fatal(err)
	}

	send := func(commands ...*matchingv1.Command) {
		t.Helper()
		if err := stream.Send(&matchingv1.TradeRequest{Commands: commands}); err != nil {
			t.Fatal(err)
		}
	}
	receive := func(n int) []*matchingv1.Report {
		t.Helper()
		var reports []*matchingv1.Report
		for len(reports) < n {
			response, err := stream.Recv()
			if err != nil {
				t.Fatal(err)
			}
			reports = append(reports, response.GetReports()...)
		}
		return reports
	}
	order := func(ref uint64, side matchingv1.Side, price, quantity int64) *matchingv1.Command {
		return &matchingv1.Command{ClientRef: ref, Symbol: symbol, Action: &matchingv1.Command_NewOrder{
			NewOrder: &matchingv1.NewOrder{Side: side, Price: price, Quantity: quantity}}}
	}

	// 兩筆掛單受理後，一筆買單成交賣單（受理與兩筆成交），一筆數量為 0 的訂單被拒絕。
	send(order(1, matchingv1.Side_SIDE_SELL, 100, 5), order(2, matchingv1.Side_SIDE_BUY, 90, 5))
	resting := receive(2)[1].GetOrderId()
	send(order(3, matchingv1.Side_SIDE_BUY, 100, 5), order(4, matchingv1.Side_SIDE_BUY, 100, 0))
	receive(4)
	send(&matchingv1.Command{ClientRef: 5, Symbol: symbol, Action: &matchingv1.Command_CancelOrder{
		CancelOrder: &matchingv1.CancelOrder{OrderId: resting}}})
	if report := receive(1)[0]; report.GetCanceled() == nil {
		t.Fatalf("撤單回報 %v", report)
	}

	cancel()
	select {
	case <-ended:
	case <-time.After(timeout):
		t.Fatal("串流沒有結束")
	}

	var data metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &data); err != nil {
		t.Fatal(err)
	}
	exported := map[string]map[string]bool{}
	// add 依收集端 Prometheus 的預設規則登記名稱與屬性，「.」轉為「_」。
	add := func(name string, attributes []string, extra ...string) {
		if exported[name] == nil {
			exported[name] = map[string]bool{}
		}
		for _, key := range append(attributes, extra...) {
			exported[name][strings.ReplaceAll(key, ".", "_")] = true
		}
	}
	for _, scope := range data.ScopeMetrics {
		for _, item := range scope.Metrics {
			name := strings.ReplaceAll(item.Name, ".", "_")
			switch item.Unit {
			case "":
			case "s":
				name += "_seconds"
			default:
				t.Fatalf("%s 的單位 %q 沒有換算規則", item.Name, item.Unit)
			}
			switch d := item.Data.(type) {
			case metricdata.Sum[int64]:
				if d.IsMonotonic {
					name += "_total"
				}
				for _, p := range d.DataPoints {
					var keys []string
					for _, kv := range p.Attributes.ToSlice() {
						keys = append(keys, string(kv.Key))
					}
					add(name, keys)
				}
			case metricdata.Gauge[int64]:
				for _, p := range d.DataPoints {
					var keys []string
					for _, kv := range p.Attributes.ToSlice() {
						keys = append(keys, string(kv.Key))
					}
					add(name, keys)
				}
			case metricdata.Histogram[float64]:
				for _, p := range d.DataPoints {
					var keys []string
					for _, kv := range p.Attributes.ToSlice() {
						keys = append(keys, string(kv.Key))
					}
					add(name+"_bucket", keys, "le")
					add(name+"_sum", keys)
					add(name+"_count", keys)
				}
			default:
				t.Fatalf("%s 的類型不符：%T", item.Name, item.Data)
			}
		}
	}
	// 成交、撤單與拒絕都要確實被記錄，否則比對的依據不完整。
	for _, name := range []string{"matching_trades_total", "matching_commands_total", "matching_rejections_total"} {
		if exported[name] == nil {
			t.Fatalf("沒有匯出 %s：%v", name, exported)
		}
	}
	return exported
}
