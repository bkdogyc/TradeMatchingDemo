# [F261229815] Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature
- Design / ADR: 無，設計寫在本檔

## 技術方案
### 指標套件（T01）
新增 `internal/telemetry`。撮合核心不依賴它，server 只透過 `*Metrics` 的方法記錄。

**`metrics.go`**
- `NewMetrics(provider metric.MeterProvider, symbols []string, queueLength func(symbol string) int) (*Metrics, error)` 建立 requirements.md 表列的七個指標。名稱、單位（耗時為 `s`）與屬性以該表為準。
- 方法：記錄階段耗時、請求總時間、指令數、拒絕數、成交筆數，以及串流開始與結束。
- 已知交易對的屬性組合在建立時算好並重複使用，避免每則請求重新配置。
- 兩個 histogram 使用相同分界：由 1 微秒到 10 秒，每個數量級取 1、2.5、5。
- `matching.queue.length` 用 observable gauge，匯出時才以 `queueLength` 讀取，每個交易對一個值。

**`telemetry.go`**
- `Start(ctx, symbols, queueLength, logger) (*Telemetry, error)` 建立 exporter、`PeriodicReader` 與 `MeterProvider`，提供 `Metrics` 與 `Shutdown(ctx)`。建立時不等待連線。
- `OTEL_EXPORTER_OTLP_ENDPOINT` 與 `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` 都沒有值時，明確指定 `http://127.0.0.1:4317`；SDK 自己的預設會使用 TLS。有值時交給 SDK 解析。
- Resource 先放 `service.name=tradematching`，再套用環境變數，讓 `OTEL_SERVICE_NAME` 優先。
- 匯出週期沿用 SDK 預設，可用 `OTEL_METRIC_EXPORT_INTERVAL` 調整。
- 停用 SDK 的時間序列數量上限（若該版本提供此設定）。屬性值都來自有限集合，不需要上限，交易對很多時也不會被併入溢位序列。
- 匯出錯誤：以包裝的 exporter 攔下 `Export` 的錯誤，用 `logger` 寫 Error「匯出失敗」後回傳 nil。不設定 OpenTelemetry 的全域 provider 與 error handler，避免同一行程的多個服務互相影響。

### server 層（T02）
- `Engine.QueueLength(symbol) int`（`internal/matching/engine.go`）回傳佇列中的批次數，不影響撮合路徑。
- `ObserveConfig` 新增 `Metrics *telemetry.Metrics`。nil 時不記錄指標，既有行為不變。
- 請求狀態改為逐交易對累計：指令數（限價、市價、撤單）、成交筆數，以及 `queue`、`match`、`deliver` 耗時；拒絕數改為逐原因累計，格式檢查的拒絕與找不到訂單的撤單都計入。請求記錄的欄位與數值維持不變。
- 請求結束（完成或中斷）時，在寫記錄的同一處、釋放 `session.mu` 之後，一次記錄該請求的全部指標。
- 有效指令只計核心已處理的張數。撤銷不存在的訂單同時計入有效指令與拒絕。
- 沒有發生的階段不記樣本：沒有等待就沒有 `backpressure`；某交易對沒有任何一段被處理，就沒有它的 `queue`、`match`、`deliver`；中斷時尚未開始傳送就沒有 `send`。
- `reason` 使用固定的英文值，由 `RejectReason` 的列舉名稱去掉 `REJECT_REASON_` 前綴並轉小寫（例如 `unknown_symbol`、`invalid_quantity`、`order_not_found`）。`type` 為 `limit`、`market`、`cancel`。
- 未知交易對的名稱不得傳入任何指標方法。
- 開啟中的串流數在 `Trade` 開始與結束時增減。

**串流結束前等待進行中的寫入**（F261229890 審查遺留的 P2 `completed-request-log-lost-on-shutdown`）：請求取出後、記錄與指標寫完前，`Trade` 不得返回。以 `sync.WaitGroup` 登記，`Add` 一律在持有 `mu` 取出請求時執行；`close()` 先在 `mu` 內收尾再等待，因此之後不會有新的 `Add`。不等待可能卡在流量控制的 `Send`。這使「樣本數等於請求數」在停止服務時仍成立。

### 進入點（T03）
- `-observe` 開啟時才呼叫 `telemetry.Start`，並設定 `ObserveConfig.Metrics`；關閉時不建立任何 exporter。`-observe` 的說明文字補上會匯出指標。
- 停止順序：gRPC 停止（等待各串流寫完）→「服務停止」記錄 → 以 5 秒為限 `Shutdown` 送出剩餘指標 → 關閉引擎。`Shutdown` 的錯誤只寫 Error 記錄，不影響 `run` 的回傳值。
- 監聽失敗等提前返回的路徑也要釋放已建立的資源。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/telemetry/metrics.go` | 指標定義與記錄方法 | FR-001、BR-005 |
| `internal/telemetry/telemetry.go` | 匯出、服務名稱、停止 | FR-001、FR-003、FR-004、BR-001、BR-002、BR-006 |
| `internal/matching/engine.go` | `QueueLength` | FR-001 |
| `internal/server/observe.go` | 逐交易對與逐原因累計、記錄指標 | FR-001、BR-003、BR-004 |
| `internal/server/server.go`、`session.go` | 串流數、拒絕原因、等待進行中的寫入 | FR-001、BR-003 |
| `cmd/matching/main.go` | 開啟與停止匯出 | FR-002～FR-004 |
| `go.mod`、`go.sum` | OpenTelemetry v1.46.0，grpc 升到 v1.83.1 | 非功能需求 |

## 實作任務
### T01 — 建立指標並以 OTLP 匯出
- Scenario IDs: F261229815-AC004、AC007
- 步驟：`tool X01` → 寫測試 → RED → 實作 → `tool X03` → GREEN。X03 要在程式與測試都已引用套件之後才執行，否則會移除剛加入的套件。
- RED：`internal/telemetry/telemetry_test.go`，目前沒有 `NewMetrics` 與 `Start`。
  - `TestMetrics`：以 `ManualReader` 檢查七個指標的名稱、類型、單位與屬性；AC004 的四個樣本各落在不同區間，分界第一個為 0.000001、最後一個為 10。
  - `TestStart`：以行程內的 OTLP 接收端確認 `Shutdown` 會送出剩餘指標；服務名稱預設值與 `OTEL_SERVICE_NAME` 覆寫；接收端不回應時 `Shutdown` 在期限內返回並有「匯出失敗」記錄。
- GREEN：新增 `metrics.go`、`telemetry.go`。
- Dependencies: 無

### T02 — 每則請求與串流都計入指標
- Scenario IDs: F261229815-AC001、AC002、AC003
- RED：`internal/server/metrics_test.go` 的 `TestServerMetrics` 使用 `ManualReader`，目前沒有 `ObserveConfig.Metrics` 與 `QueueLength`。
  - AC001：指令、成交、拒絕的數值與屬性，請求總時間的樣本數，沒有 `backpressure` 樣本。
  - AC002：開 3 條結束 1 條後為 2；兩個交易對都有佇列長度。另以會阻塞的 Sink 占住撮合 goroutine 並多排幾批，確認佇列長度不是固定為 0。
  - AC003：100 個未知名稱只產生一組 `unknown_symbol`，並檢查所有指標的所有屬性值都不含這些名稱。
  - 中斷的請求也計入一筆請求總時間。
  - 回歸：以會阻塞的 log handler 擋住「請求完成」的寫入後取消串流，確認 `Trade` 在放行前不返回，且「請求完成」早於「串流結束」。
- GREEN：修改 `engine.go`、`observe.go`、`server.go`、`session.go`。
- Dependencies: T01

### T03 — 開啟觀測時匯出指標
- Scenario IDs: F261229815-AC001、AC005、AC006、AC007
- RED：`cmd/matching/metrics_test.go` 的 `TestExport` 經由 `run` 啟動，沿用 `log_test.go` 的 helper，目前 `-observe` 不匯出任何資料。
  - AC001：行程內 OTLP 接收端收到的最後一份累計值符合場景的全部數值。
  - AC005：設定位址但不加 `-observe`，接收端的 `Accept` 次數為 0。
  - AC006：分別使用已關閉的埠，以及接受連線但不回應的 TCP 監聽；確認回報完整、10 秒內停止、「匯出失敗」在 stderr，stdout 只有 `listening on` 一行。
  - AC007：預設名稱與覆寫。
  - 在此檔新增 `TestMain`，啟動行程內接收端並把 `OTEL_EXPORTER_OTLP_ENDPOINT` 指向它，讓既有的 `TestObserveFlags` 不會連到開發機上真正的收集端，也不必等待 5 秒。個別測試以 `t.Setenv` 覆寫。
- GREEN：修改 `main.go`。
- Dependencies: T02

### 給 Worker 的共同要求
- 開始前先執行 `review-fix-context F261229815`。結果不是空陣列時，這次是審查修正：必須修正列出的每一項並補回歸測試，只重跑既有測試不算完成。
- Hook 會擋下 `gofmt`，請自行檢查修改過的檔案，特別是結構欄位與行尾註解的對齊。
- 不修改其他功能的場景測試。
- 註解與記錄訊息使用繁體中文。

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229815-AC001 | T02、T03 | gRPC、服務程式 | `TestServerMetrics`、`TestExport`（完整驗證） |
| F261229815-AC002 | T02 | gRPC | `TestServerMetrics` |
| F261229815-AC003 | T02 | gRPC | `TestServerMetrics` |
| F261229815-AC004 | T01 | 指標 | `TestMetrics` |
| F261229815-AC005 | T03 | 服務程式 | `TestExport` |
| F261229815-AC006 | T03 | 服務程式 | `TestExport` |
| F261229815-AC007 | T01、T03 | 匯出、服務程式 | `TestStart`、`TestExport`（完整驗證） |

測試名稱或其註解須包含完整的 Scenario ID。

## Tasks manifest
見 tasks.json：T01～T03 依序執行，無 ADR，timeout 540 秒。tools 只有 X01（安裝 OpenTelemetry v1.46.0）與 X03（`go mod tidy`），都只改 `go.mod`、`go.sum`，由 T01 使用。

## 驗證命令
- `go vet ./...`
- `go test -count=1 -p 1 ./...`（含核心的吞吐量與配置測試）
- `go test -race -count=1 ./internal/... ./cmd/...`

## 風險、遷移與回復
- grpc 由 v1.81.1 升到 v1.83.1，由既有的 gRPC 測試把關。安裝套件需要網路。
- 串流中斷時，仍在核心處理的那一段不計入指令數、成交筆數與階段耗時，每次中斷最多少計一段。撮合結果不受影響。
- 指標在請求結束時才記錄，回報卡住時最多延後到串流中斷（預設 10 秒）。
- `close()` 等待進行中的記錄寫入；stderr 若被阻塞，串流結束會隨之延後。`close()` 原本就會寫記錄，因此沒有新增阻塞的種類。
- 收集端無法連線時，停止服務最多多花 5 秒。
- 開啟觀測的效能影響在 F261229847 量測。
- 沒有資料遷移；還原 commit 即可回復。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
