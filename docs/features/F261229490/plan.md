# [F261229490] Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature
- Design / ADR: 無，設計寫在本檔

## 技術方案
### 本機環境與儀表板（T01）
**`deploy/observability/compose.yaml`**
- 單一服務，映像檔 `grafana/otel-lgtm:0.44.0`（2026-12 查得的最新發行版）。
- 連接埠只有 `127.0.0.1:3000:3000` 與 `127.0.0.1:4317:4317`。
- 以唯讀方式掛載兩個檔案，路徑依該映像檔的說明：
  - `./dashboards.yaml` → `/otel-lgtm/grafana/conf/provisioning/dashboards/custom.yaml`
  - `./matching.json` → `/otel-lgtm/grafana/conf/provisioning/dashboards/custom/matching.json`
- 不掛載資料目錄，容器刪除後資料即消失。

**`deploy/observability/dashboards.yaml`**：Grafana 的 dashboard provider（`apiVersion: 1`、`type: file`），`path` 為 `/otel-lgtm/grafana/conf/provisioning/dashboards/custom`，`foldersFromFilesStructure: false`。

**`deploy/observability/matching.json`**
- 資料來源使用 `type: datasource`、`query: prometheus` 的範本變數 `${datasource}`，不寫死 UID。
- 面板：各階段 p50／p95／p99、請求總耗時 p50／p95／p99、各交易對成交速率、各交易對佇列長度、各原因拒絕速率。
- 收集端的 Prometheus 依預設規則轉換名稱：`.` 轉為 `_`，單位秒加 `_seconds`，只增計數加 `_total`，histogram 另有 `_bucket`、`_sum`、`_count`。例如 `matching_phase_duration_seconds_bucket`、`matching_trades_total`、`matching_queue_length`。
- 百分位以 `histogram_quantile` 計算，`sum by` 必須保留 `le`；速率使用 `$__rate_interval`。

### 操作說明（T02）
`README.md` 的修改：
- 「啟動服務」的參數表補上 `-log-level`、`-observe`、`-slow-request`，預設值與服務相同。
- 新增「觀測」一節，內容：
  - 預設關閉；關閉時仍有服務與串流的記錄，寫在 stderr。
  - 環境變數：`OTEL_EXPORTER_OTLP_ENDPOINT`（未設定為 `http://127.0.0.1:4317`）、`OTEL_SERVICE_NAME`（`tradematching`）、`OTEL_TRACES_SAMPLER` 與 `OTEL_TRACES_SAMPLER_ARG`（未設定時取樣 1%）、`OTEL_METRIC_EXPORT_INTERVAL`（預設 60000 毫秒）。
  - 六個階段的表格：起點與終點、變慢時代表的意義。寫明 `send` 結束只代表已寫入串流，不代表客戶端已收到。
  - 追蹤的 `validate` span 若在檢查期間遇到暫停，長度包含暫停時間；記錄與指標的 `validate` 已扣除。這是 F261229627 審查 `validate-span-includes-backpressure` 的處理方式。
  - 找出最慢階段的步驟：啟動環境 → 以全部取樣、較短的指標匯出週期開啟觀測 → 下單 → 從儀表板的各階段百分位找出偏高的階段 → 以慢請求記錄的 `slowest_phase` 與 `trace_id` 查單一請求 → 停止環境。
  - 收集端無法連線時不影響撮合，停止服務最多多等 5 秒。
- 專案結構補上 `internal/telemetry/`、`deploy/observability/`、`test/observability/`。
- 不寫效能數據（F261229847）。
- 沿用 README 現有的語氣與格式，不重寫其他段落。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `deploy/observability/compose.yaml` | 新增 | FR-001、BR-001、BR-002 |
| `deploy/observability/dashboards.yaml` | 新增 | FR-001 |
| `deploy/observability/matching.json` | 新增 | FR-002、BR-003 |
| `README.md` | 觀測說明 | FR-003、BR-004 |

## 實作任務
### T01 — 本機觀測環境與儀表板
- Scenario IDs: F261229490-AC001、AC002、AC003
- RED：`test/observability/dashboard_test.go`，目前 `deploy/observability/` 不存在。測試要因檔案或內容不存在而失敗，不可以是編譯錯誤。
  - `TestCompose`（AC001）：逐行檢查文字內容。映像檔有明確的數字版本；`ports` 的每一項都以 `127.0.0.1:` 開頭且涵蓋 3000 與 4317；掛載的來源檔都存在；provider 的 `path` 等於 JSON 掛載目的地的目錄。不為了解析 YAML 新增套件。
  - `TestDashboard`（AC002）：解析 JSON，逐一確認五種資訊都有面板，並檢查對應查詢使用的指標、百分位與分組。
  - `TestDashboardMetrics`（AC003）：以真實的 gRPC 串流與 `ManualReader` 執行服務，處理成交、撤單與被拒絕的指令後，依上述規則把實際指標換算成 Prometheus 名稱與標籤。取出儀表板所有查詢的指標名稱與標籤（`{}` 內、`by (...)`、圖例），逐一比對；`le` 只允許用於 histogram。確認有解析到查詢，避免空集合也通過。
- GREEN：新增三個設定檔。
- Dependencies: 無

### T02 — README 的觀測說明
- Scenario IDs: F261229490-AC004
- RED：`test/observability/readme_test.go` 的 `TestReadme`，目前 README 沒有觀測說明。
  - 參數預設值以 `go run ./cmd/matching -h` 的輸出比對，不在測試中寫死；`-observe` 沒有顯示預設值即代表 `false`。
  - 六個階段都在同一張表，且每列都有定義與意義。
  - 環境變數、取樣 1%、`send` 的說明、compose 啟動指令與開啟觀測的指令都存在；引用的檔案路徑存在。
- GREEN：修改 `README.md`。
- Dependencies: T01

### 給 Worker 的共同要求
- 開始前先執行 `review-fix-context F261229490`。結果不是空陣列時，這次是審查修正：必須修正列出的每一項並補回歸測試，只重跑既有測試不算完成。
- 不修改 `go.mod`、`go.sum`，只使用已有的套件。
- 測試不需要 Docker 與網路。
- Hook 會擋下 `gofmt`，請自行檢查對齊。
- 文件與註解使用繁體中文。

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229490-AC001 | T01 | 設定檔 | `TestCompose` |
| F261229490-AC002 | T01 | 設定檔 | `TestDashboard` |
| F261229490-AC003 | T01 | gRPC 與設定檔 | `TestDashboardMetrics` |
| F261229490-AC004 | T02 | 文件與服務程式 | `TestReadme` |

測試名稱或其註解須包含完整的 Scenario ID。

## Tasks manifest
見 tasks.json：T01、T02 依序執行，無 ADR，不使用 tools，timeout 540 秒。

## 驗證命令
- `go vet ./...`
- `go test -count=1 -p 1 ./...`
- `go test -race -count=1 ./internal/... ./cmd/...`

## 風險、遷移與回復
- 自動驗證不啟動容器。映像檔能否啟動、儀表板能否載入與顯示數值，須由人工確認（步驟見 goal.md）。
- 指標名稱的轉換依 Prometheus 的預設規則；若映像檔改用其他規則，查詢會沒有資料。
- 之後更新映像檔版本時，須重新確認掛載路徑。
- 只新增設定與文件，還原 commit 即可回復。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
