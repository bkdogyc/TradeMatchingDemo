# F261229529 Verification Report

## 實作摘要
- 缺少修改前版本 `f46a9bb` 時，`TestBaseline` 略過並說明原因，比較程式以清楚訊息失敗。
- 新增 `BenchmarkObserveInterleaved`：四種模式逐輪交錯，分別在固定與預設垃圾回收條件下量測批次負載。
- README 更新批次表與目標結論。固定條件下預設取樣的差異為 +0.8%，落在波動範圍內；預設條件下開啟較快是回收次數較少（約少四成）造成的。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: test/perf/baseline_history_test.go, test/perf/baseline_test.go

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229529-AC001 | T01 | Passed |
| F261229529-AC002 | T01 | Passed |
| F261229529-AC003 | T02 | Passed |
| F261229529-AC004 | T02 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | 缺少歷史時 TestBaseline 失敗而非略過，比較程式訊息沒有說明需要完整歷史 | exit 1 (7db26af7b46a) | exit 0 (8881f96e06fd) | - |
| T02 | done | 沒有交錯重測程式，README 沒有固定條件的批次表與新的限制說明 | exit 1 (fae43c8fc902) | exit 0 (26169a318bb1) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (970dd1197249) |
| V03 | go test -race -count=1 ./internal/... ./cmd/... | Passed | exit 0 (417ea5957d3c) |

### Scenario Conformance

| Scenario | Step | Code | Test | Result |
|---|---|---|---|---|
| F261229529-AC001 | Given Git 歷史中沒有修改前的版本 | test/perf/baseline_test.go:97 | test/perf/baseline_history_test.go:13 | pass |
| F261229529-AC001 | When 開發者執行一般測試 | test/perf/baseline_test.go:95 | test/perf/baseline_history_test.go:27 | pass |
| F261229529-AC001 | Then 與修改前版本比較的測試標示為略過，並說明缺少哪個版本 | test/perf/baseline_test.go:98 | test/perf/baseline_history_test.go:35 | pass |
| F261229529-AC002 | Given Git 歷史中沒有修改前的版本 | test/perf/baseline/main.go:86 | test/perf/baseline_history_test.go:13 | pass |
| F261229529-AC002 | When 開發者執行與修改前版本的比較 | test/perf/baseline/main.go:80 | test/perf/baseline_history_test.go:43 | pass |
| F261229529-AC002 | Then 比較失敗，訊息指出缺少的版本並說明需要完整的 Git 歷史 | test/perf/baseline/main.go:87 | test/perf/baseline_history_test.go:55 | pass |
| F261229529-AC002 | And 沒有留下暫存檔 | test/perf/baseline/main.go:87 | test/perf/baseline_history_test.go:61 | pass |
| F261229529-AC003 | When 開發者執行批次負載的重測 | test/perf/interleaved_bench_test.go:138 | test/perf/interleaved_test.go:14 | pass |
| F261229529-AC003 | Then 四種模式逐輪交錯量測，每輪的先後順序不同 | test/perf/interleaved_bench_test.go:61 | test/perf/interleaved_test.go:47 | pass |
| F261229529-AC003 | And 分別輸出預設與固定垃圾回收條件的結果 | test/perf/interleaved_bench_test.go:140 | test/perf/interleaved_test.go:38 | pass |
| F261229529-AC003 | And 結果包含各模式的中位數、波動範圍、相對於關閉的差異與垃圾回收次數 | test/perf/interleaved_bench_test.go:93 | test/perf/interleaved_test.go:57 | pass |
| F261229529-AC003 | And 量測後垃圾回收設定恢復原狀 | test/perf/interleaved_bench_test.go:53 | test/perf/interleaved_test.go:50 | pass |
| F261229529-AC004 | When 使用者閱讀 README 的效能影響說明 | README.md:344 | test/perf/readme_test.go:135 | pass |
| F261229529-AC004 | Then README 有單指令結果表，並註明該表的模式沒有交錯量測 | README.md:350 | test/perf/readme_test.go:152 | pass |
| F261229529-AC004 | And README 有固定與預設垃圾回收條件的兩張批次結果表，各列出四種模式 | README.md:363, README.md:374 | test/perf/readme_test.go:163 | pass |
| F261229529-AC004 | And README 有修改前與關閉觀測的比較，並註明差異包含 gRPC、golang.org/x/net 與 protobuf 升級 | README.md:387 | test/perf/readme_test.go:195 | pass |
| F261229529-AC004 | And README 寫明兩項效能目標的結論，批次目標為達到、未達到或無法判定，並與固定條件的表一致 | README.md:405, README.md:406 | test/perf/readme_test.go:217 | pass |
| F261229529-AC004 | And README 列出測試機器、Go 版本、日期、重現指令，以及比較需要完整的 Git 歷史 | README.md:346, README.md:415, README.md:419 | test/perf/readme_test.go:229 | pass |

### Old Scenario Tests

| Scenario | Kind | Reason | Approved by |
|---|---|---|---|
| F261229847-AC002 | adjusts | 缺少修改前版本的 Git 歷史時略過比較；有歷史時的檢查不變 | Plan 核准 |
| F261229847-AC003 | replaces | 新功能的 BDD 以 @replaces 取代 | BDD 核准 |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T02 | X01 | exit 0 (99db2268db19) | - |
| T02 | X02 | exit 0 (e3b0c44298fc) | - |

<!-- bdd-tdd:evidence:end -->

## Code Review
本次為快速流程，沒有獨立審查。已逐步驟核對場景與程式（見上表），並把 README 的兩張批次表與 X01 原始輸出逐欄核對。沒有發現阻斷問題。

## 變更與偏差
- Changed files: `test/perf/baseline/main.go`、`test/perf/baseline_test.go`、`test/perf/baseline_history_test.go`、`test/perf/interleaved_bench_test.go`、`test/perf/interleaved_test.go`、`test/perf/load/load.go`、`test/perf/readme_test.go`、`README.md`。
- Deviations: 無。
- Tests changed after RED:
  - `test/perf/baseline_history_test.go`：RED 之後只修改函式上方的註解（加上場景 ID）並刪除一行多餘註解，斷言沒有改變。
  - `test/perf/baseline_test.go`：在 `TestBaseline` 開頭加上缺少 `f46a9bb` 時略過，這是 Plan 的 `adjusts_tests` 與 AC001 要求的行為；有歷史時原有檢查全部照舊執行。

## 未解決事項與限制
- 沒有失敗的核准測試。
- 單指令負載沒有重測，仍是非交錯、預設回收條件的數字（README 已註明）。
- 固定回收條件與服務的預設執行方式不同；實際吞吐量取決於回收設定。
- 量測各只執行一次，取決於執行機器與當時負載。
- `CLAUDE.md` 的觀測規則在本功能完成後另行補上。
- F261229847 審查的其他非阻斷項目（結束原因記錄、測試穩固性、量測程式回報連帶取消錯誤）不在本次範圍。
