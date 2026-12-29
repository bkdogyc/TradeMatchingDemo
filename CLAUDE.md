# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

以 Go（1.25 以上）撰寫的虛擬貨幣撮合服務：gRPC 雙向串流下單，委託簿只存在記憶體。撮合規則、API、拒絕原因與服務限制見 `README.md`。

## 指令

```sh
go run ./cmd/matching -symbols BTC-USDT,ETH-USDT   # -symbols 必填；-listen 預設 127.0.0.1:50051
go build ./...
gofmt -l .
go vet ./...
go test -count=1 -p 1 ./...                        # -p 1 避免其他套件干擾吞吐量量測
go test -race -count=1 ./internal/...
go test -count=1 -run '^TestReleaseSink$' -v ./test/perf   # 單一測試
go test -count=1 -v ./test/perf                    # 吞吐量與配置的實測數字
```

重新產生 protobuf（`matching.pb.go`、`matching_grpc.pb.go` 不手動修改）：

```sh
protoc -I . \
  --go_out=. --go_opt=paths=source_relative \
  --go-grpc_out=. --go-grpc_opt=paths=source_relative \
  api/matching/v1/matching.proto
```

`api/matching/v1/comment_test.go` 會比對 `.proto` 與 `.pb.go` 的註解文字，修改數值範圍相關註解時要一起更新。

## 架構

`internal/server`（gRPC、格式檢查、背壓）→ `internal/matching`（`Engine` → `Book`）。撮合核心不依賴 protobuf，型別轉換都在 server 層。

### 撮合核心

- `Engine` 為每個交易對開一個 goroutine，獨占該交易對的 `Book`；`Book` 本身沒有任何鎖。
- 回報經由 `Sink` 介面送出，每條串流的 `session` 就是一個 `Sink`。掛單記住自己的 `Sink`，所以被動成交會回到原串流。
- `Engine` 有兩個入口：`Submit` 整批排入即返回；`Process` 在回報數達到 `maxEvents` 時停在下一張訂單之前，回傳已處理張數。server 只用 `Process`。兩者都取得 `orders` slice 的所有權。
- 訂單 ID 以 `sequence*交易對數+index+1` 配置，全服務不重複但不連續；`TradeID` 則是各交易對各自遞增。
- `Book.bids`／`asks` 的最佳價都在 slice 尾端。

### 記憶體重複使用

效能需求（`test/perf`：合計每秒至少 100 萬筆成交，每筆成交配置不超過 0.05 次、64 位元組）使核心重複使用物件，因此：

- `Sink.Deliver` 不得阻塞，返回後不得保留 `events`（底層陣列會被下一批覆寫）。
- `Book.remove` 之後不得再讀取該 `resting`。
- 回收的物件與 `outbox` 必須清掉 `Sink` 參照，否則已結束的串流會留在記憶體（`TestReleaseSink`）。
- 保留量有上限（`maxFreeOrders`、`maxFreeLevels`、`maxRetainedEvents`），大量撤單後要能釋放記憶體。

### server 背壓

需同時讀 `server.go` 與 `session.go`：

- 每條串流的待送回報（`pending` 加 `sending`）超過 `MaxPendingReports` 即中斷。
- `session.wait` 在達到上限的 7/8 時暫停處理指令，`StallTimeout` 內沒有回報送出則以 `RESOURCE_EXHAUSTED` 中斷。
- 送進引擎的額度為 `min(剩餘額度, maxEventsPerTurn)`，避免單一串流長時間占用撮合 goroutine。

`report.message()` 以 `default` 分支處理 `matching.Trade`，新增 `EventKind` 時必須加上對應的 `case`，否則會被當成成交送出。

### 停止流程

`main` 的 `stopGracefully` 與 server 層配合：

- 客戶端半關閉後串流仍保持開啟以傳送成交回報，單靠 `GracefulStop` 不會結束。要先呼叫 `Server.Drain`：不再受理新訊息，處理中的訊息（`active`）歸零後關閉 `drained`，各串流送完佇列才結束。
- 停止期限到或收到第二次訊號時，`Abandon` 放棄尚未處理的指令，最多再等 `wrapUpTimeout`，仍未結束才依序呼叫 `NotifyStop` 與 `grpcServer.Stop`。
- 已排入引擎的批次一定要等到撮合完成才能 `endMessage`，否則 `drained` 關閉後還會有新的成交回報。
- 接收端須先設定 `session.abandoned` 再 `endMessage`，傳送端才看得到標記。

### 觀測（OpenTelemetry）

`internal/telemetry` 負責匯出指標、追蹤與記錄，server 層在 `-observe` 開啟時使用。以下規則不可破壞：

- 撮合核心不依賴 OpenTelemetry，只以批次為單位取時間，不逐單觀測。
- 關閉觀測時不得有逐請求的成本。
- 持有 `session.mu` 時不寫記錄、不結束 span。
- 未知交易對的名稱不得成為指標屬性。

## 慣例

- 價格與數量是 `int64`，1 代表 0.00000001。價格 × 數量會溢位，服務不計算成交金額。
- 註解、錯誤訊息、文件與 commit 訊息使用繁體中文；commit 以 `feat:`、`fix:`、`perf:`、`docs:`、`chore:`、`test:` 開頭。
- `docs/features/<ID>/` 是各功能的需求、`acceptance.feature`、計畫與驗證紀錄；測試註解中的 `F261228221-AC001` 這類編號指向其中的驗收條件。
