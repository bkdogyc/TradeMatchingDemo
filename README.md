# TradeMatching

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

| 參數 | 預設值 | 說明 |
|---|---|---|
| `-symbols` | 無（必填） | 可交易的交易對，以逗號分隔；名稱不可為空或重複 |
| `-listen` | `127.0.0.1:50051` | 監聽位址 |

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

客戶端半關閉後，服務仍會保持串流以傳送回報，所以 `grpcurl` 收完回報後會等到 `-max-time`，並以 `DeadlineExceeded` 結束，這是預期行為。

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

## 注意事項與限制

- **不持久化**：服務停止後委託簿即消失。
- **沒有身分驗證與 TLS**：任何串流只要提供正確的交易對與訂單 ID 就能撤單。預設只監聽本機，請勿直接對外開放。
- **斷線**：已受理的掛單留在委託簿並可成交，斷線期間的回報不補送。
- **必須邊送邊讀**：每條串流待送回報上限為 262,144 筆。達到上限的 7/8 時暫停處理指令，連續 10 秒沒有回報送出則以 `RESOURCE_EXHAUSTED` 中斷；超過上限立即中斷。中斷時一則訊息可能只處理了一部分。
- **不包含**：餘額與風控檢查、手續費、自成交防護、委託簿深度查詢、修改訂單、停損單。

## 開發

### 專案結構

```text
cmd/matching/        服務進入點
internal/matching/   撮合核心：委託簿與引擎
internal/server/     gRPC 介面：格式檢查、轉換與回報傳送
api/matching/v1/     proto 定義與產生的 Go 程式碼
test/perf/           吞吐量與記憶體配置測試
docs/                各功能的需求、計畫與驗證紀錄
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

### 重新產生 protobuf

需要 `protoc`、`protoc-gen-go` 與 `protoc-gen-go-grpc`：

```sh
protoc -I . \
  --go_out=. --go_opt=paths=source_relative \
  --go-grpc_out=. --go-grpc_opt=paths=source_relative \
  api/matching/v1/matching.proto
```
