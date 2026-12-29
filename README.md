# TradeMatching

本專案用以測試個人開發 BDD+TDD的工作流程使用。

以 Go 撰寫的簡化版虛擬貨幣撮合服務。下單、撤單與回報都經由 gRPC 雙向串流，委託簿只存在記憶體中。

- **撮合規則**：價格優先、同價 FIFO，成交價採掛單方價格。
- **指令**：限價單、市價單、撤單。
- **平行處理**：每個交易對由專屬的 goroutine 撮合，不同交易對互不阻塞。
- **數值**：價格與數量使用 `int64`，單位為 0.00000001。
- **效能目標**：撮合核心合計每秒至少 100 萬筆成交（不含 gRPC 與網路）。

## 運行流程

### 整體流程

```mermaid
flowchart TB
    subgraph C["客戶端"]
        req(["送出指令<br/>TradeRequest"])
        res(["收到回報<br/>TradeResponse"])
    end

    subgraph G["gRPC 服務層（每條串流）&emsp;&emsp;&emsp;&emsp;&emsp;&emsp;&emsp;&emsp;&emsp;&emsp;&emsp;&emsp;&emsp;&emsp;"]
        parse{{"格式檢查"}}
        room{{"待送回報<br/>還有額度？"}}
        pause["暫停處理指令"]
        pending[("待送回報佇列")]
        send["傳送回報"]
        abort(["中斷串流<br/>RESOURCE_EXHAUSTED"])
    end

    subgraph E["撮合核心（每個交易對）"]
        queue[("指令佇列")]
        match["專屬 goroutine<br/>依序撮合"]
        book[("委託簿")]
        out["依串流彙整事件"]
    end

    req --> parse
    parse -->|有效| room
    parse -->|無效：拒絕回報| pending
    room -->|是| queue
    room -->|否| pause
    pause -->|有回報送出| room
    pause -->|10 秒沒有回報送出| abort
    queue --> match
    match <--> book
    match --> out
    out --> pending
    pending --> send
    send --> res

    classDef client fill:#dbeafe,stroke:#2563eb,stroke-width:1.5px,color:#1e3a8a
    classDef grpc fill:#ede9fe,stroke:#7c3aed,stroke-width:1.5px,color:#4c1d95
    classDef core fill:#dcfce7,stroke:#16a34a,stroke-width:1.5px,color:#14532d
    classDef decision fill:#fef9c3,stroke:#ca8a04,stroke-width:1.5px,color:#713f12
    classDef danger fill:#fee2e2,stroke:#dc2626,stroke-width:1.5px,color:#7f1d1d

    class req,res client
    class pending,send,pause grpc
    class queue,match,book,out core
    class parse,room decision
    class abort danger

    style C fill:transparent,stroke:#2563eb,stroke-dasharray:4 4
    style G fill:transparent,stroke:#7c3aed,stroke-dasharray:4 4
    style E fill:transparent,stroke:#16a34a,stroke-dasharray:4 4
```

1. 一則 `TradeRequest` 可包含多個指令。服務先逐一檢查格式，無效的指令直接回拒絕回報。
2. 有效指令依交易對分組，分段送入各交易對的指令佇列。同一串流、同一交易對的指令依送出順序處理。
3. 撮合產生的事件依串流分開彙整。掛單方成交時，回報送到當初下單的串流。
4. 客戶端讀取太慢時，服務暫停處理該串流的指令，見[注意事項與限制](#注意事項與限制)。

### 單一指令的撮合流程

```mermaid
flowchart TB
    start(["收到有效指令"]) --> kind{{"指令種類"}}

    kind -->|撤單| found{{"掛單仍在<br/>委託簿？"}}
    found -->|是| canceled(["撤單成功<br/>Canceled"])
    found -->|否| notfound(["拒絕<br/>ORDER_NOT_FOUND"])

    kind -->|限價單或市價單| accepted["受理<br/>Accepted"]
    accepted --> cross{{"還有剩餘數量，<br/>且能與對手方<br/>最佳價成交？"}}
    cross -->|是| trade["成交最早的掛單<br/>雙方收到 Trade"]
    trade --> cross
    cross -->|否| rest{{"剩餘數量"}}
    rest -->|為 0| filled(["完全成交"])
    rest -->|限價單| book[("掛入委託簿")]
    rest -->|市價單| mcancel(["取消剩餘數量<br/>Canceled"])

    classDef io fill:#dbeafe,stroke:#2563eb,stroke-width:1.5px,color:#1e3a8a
    classDef core fill:#dcfce7,stroke:#16a34a,stroke-width:1.5px,color:#14532d
    classDef decision fill:#fef9c3,stroke:#ca8a04,stroke-width:1.5px,color:#713f12
    classDef danger fill:#fee2e2,stroke:#dc2626,stroke-width:1.5px,color:#7f1d1d

    class start io
    class accepted,trade,book,canceled,filled,mcancel core
    class kind,found,cross,rest decision
    class notfound danger
```

限價單「能成交」是指買價不低於最低賣價，或賣價不高於最高買價。市價單只要對手方有掛單就能成交。

## 使用方式

### 需求

Go 1.25 以上。

### 啟動服務

```sh
go run ./cmd/matching -symbols BTC-USDT,ETH-USDT
```

或先編譯再執行：

```sh
go build -o matching ./cmd/matching
./matching -listen 127.0.0.1:50051 -symbols BTC-USDT,ETH-USDT
```

啟動成功會輸出 `listening on 127.0.0.1:50051`。按 `Ctrl+C`（或送出 `SIGTERM`）停止服務，委託簿隨之清空。

停止服務時依序進行：

1. 不再受理新的訊息與串流。停止開始後送出的訊息沒有任何回報，新的串流以 `UNAVAILABLE` 失敗。
2. 停止期限內，已收到的訊息照常處理完，包含掛單方的被動成交回報。
3. 各串流送完回報後，以 `UNAVAILABLE` 與訊息「服務停止」結束。客戶端收到這個狀態，代表在它之前的回報沒有遺漏。
4. 超過停止期限（`-shutdown-timeout`，預設 10 秒）仍未送完（例如客戶端停止讀取）時，若還有訊息在處理，服務先放棄尚未處理的指令並收尾最多 1 秒，讓其他串流送完回報、正常結束，之後才強制中斷剩餘串流。stderr 寫一行「強制中斷剩餘串流」的 Warn 記錄，未送出的回報遺失。
5. 訊息被放棄的串流若在收尾期間送完回報，以 `UNAVAILABLE` 與訊息「服務停止，指令未處理完」結束。客戶端收到這個狀態，代表在它之前的回報沒有遺漏，沒有回報的指令未被處理。

等待期間收到第二次停止訊號（再按一次 `Ctrl+C`，或再送出 `SIGINT`、`SIGTERM`）會立即進入第 4 點的收尾與強制中斷，不再等停止期限。開啟 `-observe` 時，串流結束後另有最多 5 秒送出剩餘的觀測資料。

有客戶端只連線、不送資料時，強制中斷最多可能延後約 5 秒。部署環境的寬限期應大於停止期限、收尾的 1 秒與上述時間的總和。

| 參數 | 預設值 | 說明 |
|---|---|---|
| `-symbols` | 無（必填） | 可交易的交易對，以逗號分隔；名稱不可為空或重複 |
| `-listen` | `127.0.0.1:50051` | 監聽位址 |
| `-log-level` | `info` | stderr 的記錄層級：`debug`、`info`、`warn`、`error`。開啟 `-observe` 時，`debug` 會為每則請求寫一行各階段耗時 |
| `-observe` | `false` | 量測每則請求的各階段耗時、記錄慢請求，並以 OTLP 匯出指標、追蹤與記錄，見[觀測](#觀測) |
| `-slow-request` | `100ms` | 請求總耗時達到此值即記為慢請求，須大於 0；開啟 `-observe` 時生效 |
| `-shutdown-timeout` | `10s` | 停止服務時等各串流送完回報的期限，逾期強制中斷，須大於 0 |

### 以 grpcurl 下單

服務沒有開啟 gRPC reflection，需要指定 proto 檔。以下在專案根目錄執行，送出一張價格 65000、數量 0.5 的賣單，以及一張數量相同的買單：

```sh
grpcurl -plaintext -max-time 3 \
  -import-path api -proto matching/v1/matching.proto \
  -d '{"commands":[
        {"clientRef":1,"symbol":"BTC-USDT","newOrder":{"side":"SIDE_SELL","price":"6500000000000","quantity":"50000000"}},
        {"clientRef":2,"symbol":"BTC-USDT","newOrder":{"side":"SIDE_BUY","price":"6500000000000","quantity":"50000000"}}
      ]}' \
  127.0.0.1:50051 matching.v1.MatchingService/Trade
```

客戶端半關閉後，服務仍會保持串流以傳送回報（直到客戶端取消或服務停止），所以 `grpcurl` 收完回報後會等到 `-max-time`，並以 `DeadlineExceeded` 結束，這是預期行為。

### 以 Go 客戶端下單

下面的程式送出一賣一買，收到雙方的受理與成交回報後結束。module 名稱 `tradematching` 無法直接下載，因此請把它放在本專案內（例如 `examples/client/main.go`），以 `go run ./examples/client` 執行。其他專案請用 `api/matching/v1/matching.proto` 自行產生程式碼。

```go
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	matchingv1 "tradematching/api/matching/v1"
)

func main() {
	conn, err := grpc.NewClient("127.0.0.1:50051",
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()

	// 取消 ctx 會結束串流。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	stream, err := matchingv1.NewMatchingServiceClient(conn).Trade(ctx)
	if err != nil {
		log.Fatal(err)
	}

	order := func(ref uint64, side matchingv1.Side) *matchingv1.Command {
		return &matchingv1.Command{
			ClientRef: ref,
			Symbol:    "BTC-USDT",
			Action: &matchingv1.Command_NewOrder{NewOrder: &matchingv1.NewOrder{
				Side:     side,
				Price:    65_000_00000000, // 65000
				Quantity: 50000000,        // 0.5
			}},
		}
	}
	// 只送少量指令，先送再讀即可；大量下單時必須用另一個 goroutine 同時讀取。
	err = stream.Send(&matchingv1.TradeRequest{Commands: []*matchingv1.Command{
		order(1, matchingv1.Side_SIDE_SELL),
		order(2, matchingv1.Side_SIDE_BUY),
	}})
	if err != nil {
		log.Fatal(err)
	}

	// 兩筆受理加上雙方各一筆成交。
	for received := 0; received < 4; {
		response, err := stream.Recv()
		if err != nil {
			log.Fatal(err)
		}
		for _, report := range response.GetReports() {
			received++
			switch event := report.GetEvent().(type) {
			case *matchingv1.Report_Accepted:
				fmt.Printf("受理 client_ref=%d order_id=%d\n", report.GetClientRef(), report.GetOrderId())
			case *matchingv1.Report_Trade:
				fmt.Printf("成交 order_id=%d price=%d quantity=%d remaining=%d\n",
					report.GetOrderId(), event.Trade.GetPrice(), event.Trade.GetQuantity(), event.Trade.GetRemaining())
			default:
				fmt.Println(report)
			}
		}
	}
}
```

服務剛啟動時的輸出：

```text
受理 client_ref=1 order_id=1
受理 client_ref=2 order_id=3
成交 order_id=3 price=6500000000000 quantity=50000000 remaining=0
成交 order_id=1 price=6500000000000 quantity=50000000 remaining=0
```

訂單 ID 由系統指派，全服務不重複，但不保證連續。

## API 重點

完整定義與註解見 [`api/matching/v1/matching.proto`](api/matching/v1/matching.proto)。唯一的 RPC 是 `matching.v1.MatchingService/Trade`。

### 指令

| 指令 | 欄位 | 說明 |
|---|---|---|
| `new_order` | `side`、`price`、`quantity`、`type` | `type` 未指定視為限價單；市價單的 `price` 必須是 0 |
| `cancel_order` | `order_id` | 撤銷掛單的剩餘數量 |

兩種指令都需要 `symbol`。`client_ref` 是下單方自訂的對照編號，系統不以它去重。

### 回報

| 回報 | 說明 |
|---|---|
| `accepted` | 訂單已受理，附上系統指派的 `order_id` |
| `trade` | 成交：`trade_id`、`price`、`quantity`、`remaining`。成交回報不含 `client_ref`，請以 `order_id` 對應 |
| `canceled` | 撤單成功，或市價單未成交的剩餘數量被取消 |
| `rejected` | 指令被拒絕，附上原因 |

| 拒絕原因 | 意義 |
|---|---|
| `REJECT_REASON_UNKNOWN_SYMBOL` | 交易對不在啟動清單中 |
| `REJECT_REASON_INVALID_ORDER_TYPE` | 無法辨識的訂單類型 |
| `REJECT_REASON_INVALID_SIDE` | 未指定買賣方向，或指令沒有內容 |
| `REJECT_REASON_INVALID_PRICE` | 限價單價格不大於 0，或市價單價格不是 0 |
| `REJECT_REASON_INVALID_QUANTITY` | 數量不大於 0 |
| `REJECT_REASON_ORDER_NOT_FOUND` | 撤單目標不在委託簿中 |

### 價格與數量

整數 1 代表 0.00000001，最大值為 9223372036854775807（約 922 億）。

| 實際值 | 傳送值 |
|---|---|
| 65000 | `6500000000000` |
| 0.5 | `50000000` |
| 0.00000001 | `1` |

價格 × 數量的單位是 10⁻¹⁶，很容易超出 `int64`。服務不計算成交金額，客戶端計算時必須使用 128 位元或大數。

## 觀測

觀測預設關閉。關閉時不量測各階段、不匯出資料，服務與串流的記錄仍寫在 stderr。以 `-observe` 啟動後，服務量測每則請求，慢請求寫一行「慢請求」記錄（同一條串流每秒最多一行），並以 OTLP/gRPC 匯出指標、追蹤與記錄。

收集端無法連線時不影響撮合，匯出失敗只寫到 stderr，停止服務時最多多等 5 秒。

### 環境變數

匯出方式以 OpenTelemetry 的標準環境變數設定：

| 環境變數 | 未設定時 | 說明 |
|---|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://127.0.0.1:4317` | 收集端位址 |
| `OTEL_SERVICE_NAME` | `tradematching` | 服務名稱 |
| `OTEL_TRACES_SAMPLER` | 依 trace ID 取樣 1% | 追蹤的取樣方式，例如 `always_on` 全部取樣 |
| `OTEL_TRACES_SAMPLER_ARG` | 取樣比例 1%（`OTEL_TRACES_SAMPLER` 也未設定時） | 比例取樣器（例如 `traceidratio`）的參數（0 到 1）。未設定 `OTEL_TRACES_SAMPLER` 時取樣 1% 並忽略此參數；選用比例取樣器卻沒有給此參數時全部取樣 |
| `OTEL_METRIC_EXPORT_INTERVAL` | `60000` | 指標匯出週期，單位毫秒 |

取樣只影響追蹤，指標與慢請求記錄涵蓋所有請求。

### 六個階段

一則 `TradeRequest` 的處理分為六個階段。跨多個交易對或分段送入引擎的請求，各段時間會加總。

| 階段 | 起點與終點 | 變慢時代表的意義 |
|---|---|---|
| `validate` | 收到訊息到格式檢查與分組完成，不含期間的額度等待 | 單一訊息的指令太多，或服務的 CPU 不足 |
| `backpressure` | 待送回報接近上限而暫停，到重新有額度 | 客戶端讀取回報太慢 |
| `queue` | 排入交易對的指令佇列之前，到撮合 goroutine 取出該批 | 該交易對的指令量超過撮合 goroutine 的處理速度 |
| `match` | 取出該批到撮合完成 | 單批成交的掛單很多，或 CPU 不足 |
| `deliver` | 撮合完成到事件都放進各串流的待送回報佇列 | 事件或接收回報的串流很多，或串流的佇列鎖競爭 |
| `send` | 請求的指令全部處理完，到處理完當時已排入的回報都寫入串流 | 傳送端跟不上或受流量控制阻擋，通常是客戶端或網路太慢；結束只代表已寫入串流，不代表客戶端已收到 |

追蹤中的 `validate` span 若在檢查期間遇到暫停，長度包含暫停時間；記錄與指標的 `validate` 已扣除。

### 找出最慢的階段

本機觀測環境在 [`deploy/observability/compose.yaml`](deploy/observability/compose.yaml)，需要 Docker Compose。它只供開發使用，Grafana（3000）與 OTLP（4317）只綁定本機，容器刪除後資料即消失。以下指令在專案根目錄執行。

1. 啟動本機觀測環境：

   ```sh
   docker compose -f deploy/observability/compose.yaml up -d
   ```

2. 開啟觀測啟動服務。這裡改為追蹤全部取樣、每 5 秒匯出指標，並把慢請求門檻降到 1 毫秒，方便在本機觀察：

   ```sh
   OTEL_TRACES_SAMPLER=always_on OTEL_METRIC_EXPORT_INTERVAL=5000 \
     go run ./cmd/matching -symbols BTC-USDT,ETH-USDT -observe -slow-request 1ms
   ```

3. 在另一個終端機下單，例如重複執行[以 grpcurl 下單](#以-grpcurl-下單)的指令。圖表以速率計算，需要持續下單一段時間才有資料。
4. 開啟 `http://127.0.0.1:3000` 的「撮合服務」儀表板，比較各階段的 p50、p95 與 p99，找出偏高的階段，再對照上表。
5. 查單一請求：在服務的 stderr 找「慢請求」記錄，`slowest_phase` 是該請求耗時最長的階段；以同一行的 `trace_id` 在 Grafana 的 Explore 選 Tempo 資料來源查詢追蹤。只有被取樣的請求帶有 `trace_id`。沒有慢請求時，可再降低 `-slow-request`。
6. 按 `Ctrl+C` 停止服務，再停止本機觀測環境：

   ```sh
   docker compose -f deploy/observability/compose.yaml down
   ```

### 觀測對效能的影響

以下是 2026-12-29 的量測結果。測試機器：Apple M2 Pro、10 CPU、darwin/arm64；Go 版本：go1.25.1。表中數值為 10 次量測的中位數（最小～最大），百分比是中位數的差異。

#### 單指令：每則請求 1 個指令

百分比相對於關閉觀測。這張表使用預設的垃圾回收條件，同一種模式連續量測 10 次才換下一種，模式之間沒有交錯量測，差異可能含有回收次數與機器狀態的影響。

| 模式 | 每秒指令數 | p50（ms） | p99（ms） | 配置次數／指令 | 位元組／指令 | 次數 |
|---|---|---|---|---|---|---|
| 關閉觀測 | 194830（183571～220544） | 1.225（1.061～1.325） | 2.465（2.149～2.774） | 42.80（40.85～43.05） | 2482.2（2468.3～2513.3） | 10 |
| 開啟、取樣 0% | 179915（167902～201919） -7.7% | 1.313（1.169～1.456） +7.2% | 2.508（2.288～4.821） +1.7% | 55.24（52.73～55.92） +29.0% | 3336.5（3325.8～3353.4） +34.4% | 10 |
| 開啟、預設取樣 | 184718（169096～198635） -5.2% | 1.283（1.192～1.431） +4.8% | 2.506（2.331～2.785） +1.7% | 55.97（55.62～57.81） +30.8% | 3743.5（3729.6～3762.1） +50.8% | 10 |
| 開啟、取樣 100% | 163011（151941～171890） -16.3% | 1.451（1.372～1.596） +18.5% | 2.927（2.844～3.123） +18.7% | 146.07（141.58～151.79） +241.3% | 16321.7（15801.9～16809.3） +557.6% | 10 |

#### 批次：每則請求 512 個指令

百分比相對於關閉觀測。四種模式逐輪交錯量測，每一輪改變先後順序；每次量測送出 2,000,000 個指令。

##### 固定垃圾回收條件

關閉依常駐記憶體比例觸發的回收，改在用到 512 MiB 時回收，各模式的回收門檻相同。服務預設不是這樣執行；這張表用來比較觀測本身的成本。

| 模式 | 每秒指令數 | p50（ms） | p99（ms） | 配置次數／指令 | 位元組／指令 | GC 次數／百萬指令 | 次數 |
|---|---|---|---|---|---|---|---|
| 關閉觀測 | 4016333（3400894～4122137） | 1.818（1.778～1.985） | 3.812（3.345～6.741） | 18.13（18.13～18.13） | 1468.5（1463.7～1474.7） | 3.00（3.00～3.00） | 10 |
| 開啟、取樣 0% | 4028082（3633543～4117903） +0.3% | 1.828（1.797～1.915） +0.5% | 3.673（3.393～5.352） -3.6% | 18.15（18.15～18.16） +0.1% | 1471.4（1468.4～1479.2） +0.2% | 3.00（3.00～3.00） +0.0% | 10 |
| 開啟、預設取樣 | 4049542（3433812～4134761） +0.8% | 1.813（1.783～1.962） -0.3% | 3.584（3.369～6.684） -6.0% | 18.15（18.15～18.15） +0.1% | 1471.3（1467.8～1480.4） +0.2% | 3.00（3.00～3.00） +0.0% | 10 |
| 開啟、取樣 100% | 3877469（3679192～4038321） -3.5% | 1.867（1.831～1.912） +2.7% | 3.955（3.535～4.958） +3.7% | 18.54（18.54～18.54） +2.3% | 1522.9（1514.9～1531.3） +3.7% | 3.00（3.00～3.00） +0.0% | 10 |

##### 預設垃圾回收條件

| 模式 | 每秒指令數 | p50（ms） | p99（ms） | 配置次數／指令 | 位元組／指令 | GC 次數／百萬指令 | 次數 |
|---|---|---|---|---|---|---|---|
| 關閉觀測 | 1887780（1760761～1949598） | 4.046（3.926～4.307） | 6.888（6.576～18.749） | 18.16（18.15～18.16） | 1552.0（1546.9～1558.4） | 285.12（267.38～306.36） | 10 |
| 開啟、取樣 0% | 2173242（2128997～2189946） +15.1% | 3.509（3.449～3.541） -13.3% | 6.086（5.871～7.920） -11.6% | 18.17（18.17～18.17） +0.1% | 1527.3（1521.8～1529.2） -1.6% | 174.17（169.92～180.92） -38.9% | 10 |
| 開啟、預設取樣 | 2177931（2052269～2243728） +15.4% | 3.517（3.369～3.594） -13.1% | 5.907（5.765～9.118） -14.2% | 18.17（18.17～18.17） +0.1% | 1523.4（1520.2～1531.8） -1.8% | 173.67（168.42～175.92） -39.1% | 10 |
| 開啟、取樣 100% | 2167454（2125529～2212571） +14.8% | 3.484（3.401～3.562） -13.9% | 6.151（5.960～6.773） -10.7% | 18.56（18.56～18.56） +2.2% | 1602.5（1598.9～1613.1） +3.3% | 162.93（156.93～168.42） -42.9% | 10 |

預設條件下開啟觀測反而較快，同時回收次數少了約四成；固定回收條件後這個差距消失。因此較快是回收次數不同造成的（開啟後常駐的記憶體較多，回收觸發門檻隨之提高），不代表開啟觀測能提升效能。

#### 與修改前的版本比較

比較加入觀測前的版本（`f46a9bb`）與目前版本（關閉觀測），百分比相對於修改前。差異除了程式修改，也包含相依套件升級：gRPC 由 v1.81.1 升到 v1.83.1、golang.org/x/net 由 v0.51.0 升到 v0.58.0、protobuf 由 v1.36.11 升到 v1.36.12。

每則請求 1 個指令：

| 版本 | 每秒指令數 | p50（ms） | p99（ms） | 配置次數／指令 | 位元組／指令 | 次數 |
|---|---|---|---|---|---|---|
| 修改前 | 179023（164900～185209） | 1.363（1.309～1.510） | 2.684（2.610～3.377） | 41.55（41.22～41.79） | 2612.0（2585.4～2734.2） | 10 |
| 目前（關閉觀測） | 178229（170762～183345） -0.4% | 1.365（1.319～1.422） +0.2% | 2.684（2.643～2.938） +0.0% | 42.80（42.60～43.02） +3.0% | 2585.6（2562.0～2621.8） -1.0% | 10 |

每則請求 512 個指令：

| 版本 | 每秒指令數 | p50（ms） | p99（ms） | 配置次數／指令 | 位元組／指令 | 次數 |
|---|---|---|---|---|---|---|
| 修改前 | 1668668（1581779～1704035） | 4.663（4.564～4.836） | 7.638（7.405～9.513） | 18.16（18.16～18.17） | 1575.1（1572.5～1584.6） | 10 |
| 目前（關閉觀測） | 1729733（1699828～1762440） +3.7% | 4.458（4.359～4.575） -4.4% | 7.365（7.155～7.864） -3.6% | 18.16（18.16～18.16） +0.0% | 1570.1（1566.4～1572.5） -0.3% | 10 |

#### 效能目標

- 關閉觀測時與修改前的差異在波動範圍內：**未達到**。單指令的配置次數增加 3.0%，兩個版本的範圍不重疊；每秒指令數與延遲沒有看到變差。
- 預設開啟時批次吞吐量下降不超過 5%：**達到**。依固定垃圾回收條件的表，中位數差異 +0.8%，落在兩者的波動範圍內，沒有看到下降。此目標只針對批次；單指令的每秒指令數下降 5.2%（未交錯量測）。

#### 解讀與重現

- 客戶端、服務與收集端在同一個行程，配置次數與位元組包含三者。
- 開啟觀測時，指標匯出週期由預設的 60 秒縮短為 1 秒，讓量測期間包含匯出成本。
- 全部取樣且流量很高時，佇列滿會丟棄 span，因此「取樣 100%」不代表每個 span 都已匯出。
- 結果取決於機器與當時的負載；差異小於波動範圍時不能下結論。

在專案根目錄執行以下指令重現，依序為單指令、批次重測與版本比較。比較需要完整的 Git 歷史（包含 `f46a9bb`），缺少時比較程式會失敗、相關測試會略過；也需要能取得修改前版本的相依套件，模組快取沒有時需要網路。

```sh
go test -run '^$' -bench '^BenchmarkObserve$/^single$' -benchmem -count=10 ./test/perf
go test -run '^$' -bench '^BenchmarkObserveInterleaved$' -benchtime=1x -count=1 ./test/perf
go run ./test/perf/baseline
```

## 注意事項與限制

- **不持久化**：服務停止後委託簿即消失。
- **沒有身分驗證與 TLS**：任何串流只要提供正確的交易對與訂單 ID 就能撤單。預設只監聽本機，請勿直接對外開放。
- **斷線**：已受理的掛單留在委託簿並可成交，斷線期間的回報不補送。
- **訊息處理**：服務收到的訊息一定撮合完已排入引擎的部分，即使客戶端隨後取消串流。停止服務時的行為見[啟動服務](#啟動服務)。
- **必須邊送邊讀**：每條串流待送回報上限為 262,144 筆。達到上限的 7/8 時暫停處理指令，連續 10 秒沒有回報送出則以 `RESOURCE_EXHAUSTED` 中斷；超過上限立即中斷。中斷時一則訊息可能只處理了一部分。
- **不包含**：餘額與風控檢查、手續費、自成交防護、委託簿深度查詢、修改訂單、停損單。

## 開發

### 專案結構

```text
cmd/matching/          服務進入點
internal/matching/     撮合核心：委託簿與引擎
internal/server/       gRPC 介面：格式檢查、轉換與回報傳送
internal/telemetry/    指標、追蹤與記錄的 OTLP 匯出
api/matching/v1/       proto 定義與產生的 Go 程式碼
deploy/observability/  本機觀測環境：Grafana 與儀表板
test/perf/             吞吐量、記憶體配置與觀測效能測試
test/perf/load/        觀測效能量測共用的負載與統計
test/perf/baseline/    與加入觀測前版本的比較程式
test/observability/    觀測環境設定、儀表板與說明的檢查
docs/                  各功能的需求、計畫與驗證紀錄
```

### 測試

```sh
go vet ./...
go test -count=1 -p 1 ./...             # -p 1 避免其他套件干擾吞吐量量測
go test -race -count=1 ./internal/...
```

查看吞吐量與記憶體配置的實測數字：

```sh
go test -count=1 -v ./test/perf
```

量測結果取決於執行機器與當時的負載。

量測觀測對效能的影響，以及與加入觀測前的版本比較，指令見[觀測對效能的影響](#觀測對效能的影響)。一般的 `go test` 不執行觀測效能量測。

### 重新產生 protobuf

需要 `protoc`、`protoc-gen-go` 與 `protoc-gen-go-grpc`：

```sh
protoc -I . \
  --go_out=. --go_opt=paths=source_relative \
  --go-grpc_out=. --go-grpc_opt=paths=source_relative \
  api/matching/v1/matching.proto
```
