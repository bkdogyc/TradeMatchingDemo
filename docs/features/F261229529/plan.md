# [F261229529] Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature
- Design / ADR: 無

## 技術方案
### 缺少歷史（T01）
- `test/perf/baseline/main.go` 在建立暫存目錄前以 `git cat-file -e f46a9bb^{commit}` 檢查，失敗時回報「找不到修改前版本 f46a9bb，比較需要完整的 Git 歷史」。
- `TestBaseline` 在最前面做相同檢查，缺少時 `t.Skip`。新測試以 `GIT_DIR` 指向空的暫存 repo 來重現缺少歷史的情況，不改動目前的 repo。

### 批次重測（T02）
- `test/perf/interleaved_bench_test.go` 新增 `BenchmarkObserveInterleaved`，沿用 `startMode`。每一輪依序量四種模式，下一輪起點往後移一個；每次新建服務與客戶端、暖機後送出固定數量的指令。
- 兩種條件：預設（不改設定）與固定（`debug.SetGCPercent(-1)` 加 `debug.SetMemoryLimit(512 MiB)`，回收門檻與常駐記憶體無關），結束後恢復原值。每次量測前執行 `runtime.GC()`。
- `load.Result` 增加量測期間的 GC 次數，表格顯示每百萬指令的次數，用來檢查「回收次數不同造成開啟較快」的推測。
- README 依輸出更新。原本的 `BenchmarkObserve` 保留，單指令表沿用現有數字。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `test/perf/baseline/main.go` | 檢查修改前版本是否存在 | FR-002 |
| `test/perf/baseline_test.go` | 缺少歷史時略過 | FR-001 |
| `test/perf/interleaved_bench_test.go` | 交錯量測 | FR-003 |
| `test/perf/load/load.go` | 記錄 GC 次數 | FR-003 |
| `test/perf/readme_test.go` | 改為檢查新的 README 內容 | FR-004 |
| `README.md` | 重測結果與限制 | FR-004 |

## 實作任務
### T01 — 缺少修改前版本時略過比較並說明原因
- Scenario IDs: F261229529-AC001、AC002
- RED：`TestBaselineWithoutHistory` 以子行程在沒有歷史的環境執行 `TestBaseline` 與比較程式。目前前者失敗而不是略過，後者的訊息沒有說明需要完整歷史。
- GREEN：加入兩處檢查。
- Dependencies: 無

### T02 — 重測批次負載並更正 README
- Scenario IDs: F261229529-AC003、AC004
- RED：`TestInterleaved` 以 2 輪、少量指令檢查量測順序、各模式次數、GC 設定恢復，目前沒有重測程式。`TestReadmeResults` 改為檢查新內容，目前 README 不符。
- GREEN：新增重測程式與 GC 次數欄位，執行 `tool X01` 後依輸出更新 README，再執行 `tool X02` 檢查格式。
- Dependencies: T01

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229529-AC001 | T01 | 程式執行 | `TestBaselineWithoutHistory` |
| F261229529-AC002 | T01 | 程式執行 | `TestBaselineWithoutHistory` |
| F261229529-AC003 | T02 | gRPC | `TestInterleaved` |
| F261229529-AC004 | T02 | 文件 | `TestReadmeResults` |

## 舊場景測試
- `F261229847-AC002`（`adjusts_tests`）：只在缺少歷史時略過，有歷史時的檢查不變。
- `F261229847-AC003`（由 AC004 取代）：`readme_test.go` 的批次表格、重現指令與批次結論改依新內容檢查。

## Tasks manifest
見 tasks.json：T01、T02 依序執行，timeout 540 秒。tools 為 X01（批次重測，約數分鐘內）、X02（`gofmt -l .`），都不改動檔案。

## 驗證命令
- `go vet ./...`
- `go test -count=1 -p 1 ./...`
- `go test -race -count=1 ./internal/... ./cmd/...`

## 風險、遷移與回復
- 固定條件下開啟仍比關閉快時，批次目標寫「無法判定」，原因留待日後分析；本功能仍可完成。
- 固定條件與服務的預設執行方式不同，README 兩種條件都列。
- 量測期間應避免其他重負載工作。
- 只改測試程式與文件，還原 commit 即可回復。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
