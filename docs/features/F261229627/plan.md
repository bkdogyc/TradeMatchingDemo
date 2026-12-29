# [F261229627] Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature
- Design / ADR: 無，設計寫在本檔

## 技術方案
### 追蹤與記錄的匯出（T01）
擴充 `internal/telemetry`。`Start` 的簽章與指標行為不變，`Telemetry` 新增 `Tracer trace.Tracer` 與 `Logger(stderr slog.Handler) *slog.Logger`。

- 三種訊號共用同一個 Resource。位址規則與指標相同：`OTEL_EXPORTER_OTLP_ENDPOINT` 與該訊號專用的變數（`..._TRACES_ENDPOINT`、`..._LOGS_ENDPOINT`）都沒有值時，明確指定 `http://127.0.0.1:4317`。
- 取樣：`OTEL_TRACES_SAMPLER` 沒有值時使用 `TraceIDRatioBased(0.01)`；有值時不傳 sampler 選項，交給 SDK 解析。
- 追蹤使用 `BatchSpanProcessor`、記錄使用 `BatchProcessor`，都維持佇列滿時丟棄，不使用會阻塞的選項。
- 匯出錯誤比照指標：包裝 exporter，用傳入 `Start` 的 `logger` 寫 Error「匯出失敗」並附 `signal`（`metrics`、`traces`、`logs`），再回傳 nil。該 `logger` 只寫 stderr，所以不會循環。沒有資料時不呼叫匯出。
- `Shutdown(ctx)` 同時停止三個 provider，共用同一個期限，錯誤以 `errors.Join` 合併。
- 新增 `log.go`：`Logger` 回傳的 handler 把每筆記錄寫到 stderr handler 與 `otelslog`。`slog.MultiHandler` 需要 Go 1.26，因此自寫。
  - `Enabled` 以 stderr handler 為準，`-log-level` 同時適用兩邊。
  - ctx 帶有已取樣的 span 時，stderr 那份加上 `trace_id`、`span_id`；收集端那份由 `otelslog` 依 ctx 關聯，不重複加屬性。
  - `WithAttrs`、`WithGroup` 要同時套用到兩邊。修改 record 前先 `Clone`。

### server 層（T02）
`ObserveConfig` 新增 `Tracer trace.Tracer`。nil 時不建立追蹤，既有行為不變。

**根 span**
- `session.begin` 以 `WithNewRoot`、`WithTimestamp(started)` 建立 `trade.request`。串流已結束（`done`）時不建立，避免留下沒有人結束的 span；檢查與建立要在同一次持有 `mu` 時完成。
- 串流開始時以 `propagation.TraceContext` 從 gRPC metadata 讀取 `traceparent`；有效時，每個根 span 加上 link。
- 根 span 在 `write` 結束，也就是釋放 `mu` 之後，時間為 `started + total`。所有請求（完成、中斷、立即完成）都會經過 `write`，因此都會結束。
- 被取樣時才設定屬性：`stream`、`symbols`、`commands`、`rejected`、`trades`，超過段數上限時加 `truncated=true`。中斷的請求狀態設為 Error。不放價格、數量、`client_ref` 與未知交易對的名稱。

**階段 span**：只在根 span `IsRecording()` 時累計區段，並在 `write` 中一次補建，時間以 `WithTimestamp` 指定。
- `validate`：`started` 到分組完成。
- `queue`、`match`、`deliver`：每段各一個，附 `symbol`，時間取自 `matching.Result`。
- `backpressure`：每次實際等待一個。中斷時仍在等待的，結束於中斷的時間。
- `send`：全部處理完到回報送完。沒有等待傳送（沒有任何指令）的請求不建立。
- 處理區段與等待區段各保留前 32 個，任一超過就標示截斷。記錄與指標仍涵蓋全部。

**記錄關聯**：「請求完成」與「慢請求」以帶有該請求 span 的 ctx 寫入；處理請求期間的「暫停處理指令」也附上。未被取樣時使用一般 ctx。

**一併修正**：F261229815 審查的 P3 `cancel-rejection-dropped-after-overflow`。`Deliver` 在 `closed` 時仍要替處理中的請求累計 `CancelRejected`，再捨棄回報。關閉觀測時的路徑不變。

### 進入點（T03）
- 開啟觀測時設定 `ObserveConfig.Tracer`，服務與串流改用 `Telemetry.Logger` 建立的 logger；傳給 `telemetry.Start` 與回報 `Shutdown` 錯誤的仍是只寫 stderr 的 logger。
- 停止順序不變：gRPC 停止 →「服務停止」記錄 → 5 秒內送出剩餘資料 → 關閉引擎。「服務啟動」與「服務停止」因此都會送到收集端。
- `-observe` 的說明文字改為匯出指標、追蹤與記錄。
- 關閉時不建立任何匯出，記錄只寫 stderr。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/telemetry/telemetry.go` | 追蹤與記錄的匯出、取樣、停止 | FR-001、FR-003、FR-004、BR-001、BR-006、BR-007 |
| `internal/telemetry/log.go` | 同時寫到 stderr 與收集端 | FR-003 |
| `internal/server/observe.go` | 根 span、階段 span、記錄關聯 | FR-001、BR-002～BR-005 |
| `internal/server/server.go`、`session.go` | `traceparent`、暫停記錄關聯、溢出時的拒絕數 | FR-002、FR-003 |
| `cmd/matching/main.go` | 接上追蹤與記錄 | FR-003、FR-004、BR-008 |
| `go.mod`、`go.sum` | 追蹤 v1.46.0、記錄 v0.22.0、`otelslog` v0.20.1 | 非功能需求 |

## 實作任務
### T01 — 匯出追蹤與記錄
- Scenario IDs: F261229627-AC005、AC006、AC008
- 步驟：`tool X02` → 寫測試 → RED → 實作 → `tool X03` → GREEN。X03 要在程式與測試都已引用套件之後才執行。
- RED：`internal/telemetry/trace_test.go` 的 `TestTraceAndLog`，目前沒有 `Tracer` 與 `Logger`。以行程內 OTLP 接收端確認：
  - `Shutdown` 送出剩餘的 span 與記錄；取樣設定為未設定、`always_on`、`always_off` 時的取樣結果。
  - 帶有已取樣 span 的記錄，兩邊的 `trace_id`、`span_id` 相同；未取樣時 stderr 不含這兩個欄位；`With` 加上的屬性兩邊都有；層級設定同時生效。
  - 追蹤被拒絕但記錄被接受時，「匯出失敗」只出現在 stderr。
  - 接收端不回應時，三個訊號合計仍在期限內停止。
- GREEN：修改 `telemetry.go`，新增 `log.go`。
- Dependencies: 無

### T02 — 每則請求產生包含各階段的追蹤
- Scenario IDs: F261229627-AC001、AC002、AC003、AC004、AC007
- RED：`internal/server/trace_test.go` 的 `TestTrace` 使用 `tracetest.InMemoryExporter` 與同步的 span processor，目前沒有 `ObserveConfig.Tracer`。
  - AC001：追蹤編號不同、父子關係、階段齊全、時間都在根 span 之內、屬性鍵只有允許的項目。
  - AC002：`backpressure` 的長度與實際擋住 Send 的時間相符。
  - AC003：追蹤編號與客戶端不同，且有 link。
  - AC004：涵蓋停止讀取期限到期、待送回報溢出與客戶端取消；每個已開始的 span 都已結束，根 span 為 Error。以計數的 `SpanProcessor` 比對 `OnStart` 與 `OnEnd` 次數。
  - AC007：以較小的 `MaxPendingReports` 產生超過 32 段；核心三階段的 span 各 32 個並標示截斷，記錄的成交筆數等於全部成交。
  - 未取樣時沒有任何 span，慢請求記錄仍存在。
  - 溢出後撤銷不存在的訂單仍計入拒絕數。若無法穩定重現，放棄這項測試並在回報中說明，不得以固定等待時間湊出結果。
- GREEN：修改 `observe.go`、`server.go`、`session.go`。
- Dependencies: T01

### T03 — 開啟觀測時匯出追蹤與記錄
- Scenario IDs: F261229627-AC005、AC006、AC008、AC009
- RED：`cmd/matching/trace_test.go` 的 `TestExportTrace` 經由 `run` 啟動，沿用同套件既有的 helper，目前 `-observe` 只匯出指標。
  - AC005：三種取樣設定各完成 1,000 則請求，檢查收到的追蹤數與慢請求記錄。
  - AC006：以 stderr 的 `trace_id`、`span_id` 對應收集端的記錄與追蹤；收集端也有「服務啟動」「串流開始」「串流結束」「服務停止」。
  - AC008：接收端對追蹤回傳不可重試的錯誤；stderr 有「匯出失敗」，收集端的記錄沒有，下單方收到完整回報。
  - AC009：設定位址與 `OTEL_TRACES_SAMPLER=always_on` 但不加 `-observe`，`Accept` 次數為 0，stderr 有串流記錄且不含 `trace_id`。
- GREEN：修改 `main.go`。
- Dependencies: T02

### 給 Worker 的共同要求
- 開始前先執行 `review-fix-context F261229627`。結果不是空陣列時，這次是審查修正：必須修正列出的每一項並補回歸測試，只重跑既有測試不算完成。
- 持有 `session.mu` 時不寫記錄、不結束 span。
- Hook 會擋下 `gofmt`，請自行檢查修改過的檔案，特別是結構欄位與行尾註解的對齊。
- 不修改其他功能的場景測試。
- 註解與記錄訊息使用繁體中文。

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229627-AC001 | T02 | gRPC | `TestTrace` |
| F261229627-AC002 | T02 | 串流 | `TestTrace` |
| F261229627-AC003 | T02 | gRPC | `TestTrace` |
| F261229627-AC004 | T02 | 串流 | `TestTrace` |
| F261229627-AC005 | T01、T03 | 匯出、服務程式 | `TestTraceAndLog`、`TestExportTrace`（完整驗證） |
| F261229627-AC006 | T01、T03 | 匯出、服務程式 | `TestTraceAndLog`、`TestExportTrace`（完整驗證） |
| F261229627-AC007 | T02 | 串流 | `TestTrace` |
| F261229627-AC008 | T01、T03 | 匯出、服務程式 | `TestTraceAndLog`、`TestExportTrace`（完整驗證） |
| F261229627-AC009 | T03 | 服務程式 | `TestExportTrace` |

測試名稱或其註解須包含完整的 Scenario ID。

## Tasks manifest
見 tasks.json：T01～T03 依序執行，無 ADR，timeout 540 秒。tools 只有 X02（安裝追蹤與記錄套件）與 X03（`go mod tidy`），都只改 `go.mod`、`go.sum`，由 T01 使用。

## 驗證命令
- `go vet ./...`
- `go test -count=1 -p 1 ./...`（含核心的吞吐量與配置測試）
- `go test -race -count=1 ./internal/... ./cmd/...`

## 風險、遷移與回復
- 記錄套件尚未到 1.0，之後升級可能需要改程式。安裝套件需要網路。
- `OTEL_TRACES_SAMPLER` 的值無法辨識時，由 SDK 決定退回的取樣方式，可能是全部取樣。
- 開啟觀測時，每則請求都要做一次取樣判斷，未被取樣也有少量配置；實測在 F261229847。
- 串流中斷時，仍在核心處理的那一段沒有 span，根 span 的時間仍正確。
- 收集端只支援指標時，stderr 會出現追蹤與記錄的「匯出失敗」。
- 沒有資料遷移；還原 commit 即可回復。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
