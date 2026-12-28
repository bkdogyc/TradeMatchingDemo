# [F261229847] Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature
- Design / ADR: 無，設計寫在本檔

## 技術方案
### 共用的負載：`test/perf/load`（T01）
只使用修改前後都有的 API：`matchingv1`、`matching.NewEngine`、`server.New` 與零值的 `server.Config`。不得引用 `internal/telemetry` 或觀測欄位，否則無法在修改前的版本編譯。

- 客戶端開 4 條串流，各用自己的交易對，因此回報依序且可預期。每條串流同時最多有固定數量的請求未完成：單指令 64 則、批次 4 則。送出與接收在不同 goroutine。
- 指令為數量相同、可完全成交的賣單與買單，委託簿不會累積。單指令依序一賣一買；批次為 256 張賣單接 256 張買單。
- 一則請求的延遲是送出前到收到它最後一筆回報。以累計的預期回報數判斷完成，並核對受理與成交筆數；不符或逾時即回錯。
- 結果：每秒指令數、延遲 p50 與 p99、每個指令的配置次數與位元組（以 `runtime.MemStats` 前後相減，保留小數）。建立連線、暖機與停止服務不計入。
- 另提供中位數、最小值、最大值與差異百分比的計算，供兩個程式共用。

### 開啟與關閉的比較（T01）
`test/perf/observe_test.go`：
- `BenchmarkObserve/<single|batch>/<off|sampled0|sampled1|sampled100>`。服務與客戶端使用本機 TCP 的真實 gRPC。
- 開啟時以 `telemetry.Start` 匯出到行程內的收集端，收下後丟棄；記錄使用 `Telemetry.Logger`，stderr 那份寫到 `io.Discard`。門檻用預設的 100ms。取樣以環境變數設定，預設取樣就是不設定。
- 指標匯出週期設為 1 秒，讓量測期間包含匯出成本；這比預設的 60 秒頻繁，README 要註明。
- 每次 `-count` 只保留最後一次（指令數最多）的結果。`TestMain` 在有量測結果時，最後印出 Markdown 表格（中位數、最小～最大、相對於關閉的差異），以及 Go 版本、OS／架構、CPU 數與日期。沒有量測時不印任何東西。

### 與修改前的比較（T02）
`go run ./test/perf/baseline`，參數 `-rounds`（預設 10）與 `-duration`（預設 1 秒）供測試縮短時間。
- 以 `git archive f46a9bb` 解開到系統暫存目錄，不使用 `git worktree` 或 `checkout`，所以不改變 Git 狀態。
- 把 `test/perf/load` 與量測程式 `test/perf/baseline/worker` 複製到解開的版本，兩邊各自以自己的 `go.mod` 編譯成執行檔，輸出放在暫存目錄。
- 每一輪對兩種負載各執行兩個版本，並逐輪交換先後順序。每次都是新的行程，以 JSON 回傳結果。
- 印出兩個版本的中位數、最小～最大與差異百分比，以及執行環境。成功、失敗或收到中斷訊號都要刪除暫存目錄。

### README（T03）
依實際量測的輸出填寫「觀測對效能的影響」，放在「觀測」一節底下：
- 單指令與批次兩張表：四種模式的每秒指令數、p50、p99、每個指令的配置次數與位元組，皆為中位數與範圍，並列出相對於關閉的差異百分比。
- 修改前與關閉觀測的比較，註明差異包含 grpc 由 v1.81.1 升到 v1.83.1。
- 兩項目標是否達到：關閉時與修改前的差異在波動範圍內；預設開啟時批次吞吐量下降不超過 5%。依數字如實寫，未達到就寫未達到。
- 說明：客戶端、服務與收集端在同一個行程，配置次數包含三者；匯出週期縮短為 1 秒；全部取樣且流量很高時，佇列滿會丟棄 span；結果取決於機器與當時負載。
- 測試機器、Go 版本、日期、重現指令。
- 專案結構與測試段落補上新增的目錄與指令。
- 更正 `OTEL_TRACES_SAMPLER_ARG` 的說明（F261229490 審查 `sampler-arg-default-ratio`）：未設定 `OTEL_TRACES_SAMPLER` 時取樣 1% 並忽略此參數；選用比例取樣器卻沒有給參數時全部取樣。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `test/perf/load/load.go` | 共用負載與統計 | FR-002、BR-004 |
| `test/perf/observe_test.go` | 四種模式的量測 | FR-001、FR-002、BR-001 |
| `test/perf/baseline/main.go`、`worker/main.go` | 與修改前比較 | FR-003、BR-004 |
| `README.md` | 實測結果 | FR-004、BR-002、BR-003 |

## 實作任務
### T01 — 量測開啟與關閉觀測的差異
- Scenario IDs: F261229847-AC001
- RED：`test/perf/observe_test.go` 的 `TestObserveLoad` 以少量指令執行八種組合，目前沒有負載程式。檢查每個指令都有回報、五項數值都大於 0，以及收集端收到的連線、指標與追蹤符合場景。
- GREEN：新增 `load.go`。benchmark 與 `TestMain` 也放在 `observe_test.go`。
- 完成前以 `tool X04` 確認能印出單指令的表格。
- Dependencies: 無

### T02 — 以一個指令與修改前的版本比較
- Scenario IDs: F261229847-AC002
- RED：`test/perf/baseline_test.go` 的 `TestBaseline` 以 `-rounds 2 -duration 100ms` 執行比較程式，目前程式不存在。檢查輸出包含兩個版本、兩種負載的中位數、範圍與差異；執行前後的 HEAD、`git status --porcelain`、`git worktree list` 相同，暫存目錄已刪除（以 `TMPDIR` 指向測試的暫存目錄檢查）。
- GREEN：新增兩個程式。
- Dependencies: T01

### T03 — README 列出實測結果
- Scenario IDs: F261229847-AC003
- RED：`test/perf/readme_test.go` 的 `TestReadmeResults`，目前 README 沒有效能影響說明。檢查兩張表各有四種模式、中位數落在範圍內、差異百分比與中位數換算一致（容許四捨五入）；有修改前的比較與 grpc 升級的說明；兩項目標都寫明是否達到，且批次目標的結論與表中數字一致；有機器、Go 版本、日期與三個重現指令。
- GREEN：依序執行 `tool X04`、`tool X05`、`tool X06`，一次一個，期間不執行其他指令。把輸出如實寫進 README，不得挑選或修改數字；若重跑，採用最後一次完整的結果並在回報中說明原因。
- Dependencies: T02

### 給 Worker 的共同要求
- 開始前先執行 `review-fix-context F261229847`。結果不是空陣列時，這次是審查修正：必須修正列出的每一項並補回歸測試，只重跑既有測試不算完成。
- 不修改 `go.mod`、`go.sum`、服務與核心的程式。未達效能目標時如實記錄，不自行最佳化。
- 一般的 `go test` 不可執行量測；新增的測試合計應在 30 秒內完成。
- Hook 會擋下 `gofmt`，請自行檢查對齊。
- 不修改其他功能的場景測試。文件、註解與輸出使用繁體中文。

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229847-AC001 | T01 | gRPC | `TestObserveLoad` |
| F261229847-AC002 | T02 | 程式執行 | `TestBaseline` |
| F261229847-AC003 | T03 | 文件 | `TestReadmeResults` |

測試名稱或其註解須包含完整的 Scenario ID。

## Tasks manifest
見 tasks.json：T01～T03 依序執行，無 ADR，timeout 540 秒。tools 為 X04（單指令）、X05（批次）、X06（與修改前比較），都不改動檔案。

## 驗證命令
- `go vet ./...`
- `go test -count=1 -p 1 ./...`
- `go test -race -count=1 ./internal/... ./cmd/...`

## 風險、遷移與回復
- 結果受當時的機器負載影響，量測期間應避免其他重負載工作。
- Go 會把同一種模式連續跑完 10 次才換下一種，機器溫度等漂移可能影響模式之間的比較；以範圍呈現，差異小於範圍時不下結論。
- 比較程式需要能取得修改前版本的相依套件；模組快取沒有時需要網路。
- 未達效能目標時，本功能仍可完成，但會如實寫出；若要最佳化服務或核心，須另由使用者核准。
- 只新增測試程式與文件，還原 commit 即可回復。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
