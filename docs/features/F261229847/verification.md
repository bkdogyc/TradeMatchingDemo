# F261229847 Verification Report

## 實作摘要
- `test/perf/load/`：經由本機 gRPC 串流施加負載，核對每個指令都有回報，並計算吞吐量、延遲與配置。
- `test/perf/observe_test.go`：`BenchmarkObserve` 量測四種觀測模式與兩種負載，並印出結果表；一般的 `go test` 不執行量測。
- `test/perf/baseline/`：以一個指令與加入觀測前的 `f46a9bb` 比較，不改變工作目錄與 Git 狀態。
- `README.md`：列出實測結果、目標是否達到與重現方式，並更正 `OTEL_TRACES_SAMPLER_ARG` 的說明。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: test/perf/readme_test.go

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229847-AC001 | T01 | Passed |
| F261229847-AC002 | T02 | Passed |
| F261229847-AC003 | T03 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | 尚無共用負載套件 test/perf/load，八種模式與負載的組合無法量測 | exit 1 (1e554a0adc6c) | exit 0 (cc7bef1ea9e5) | - |
| T02 | done | 比較程式 test/perf/baseline 尚未實作，編譯失敗 | exit 1 (9685b95c232b) | exit 0 (3594ca365085) | - |
| T03 | done | README 尚未有「觀測對效能的影響」一節 | exit 1 (8e6468c6113b) | exit 0 (dd493ed6f205) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (2e7830376e5f) |
| V03 | go test -race -count=1 ./internal/... ./cmd/... | Passed | exit 0 (2b60c614b986) |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T01 | X04 | exit 0 (756bf6dfb7dc) | - |
| T03 | X04 | exit 0 (f16642480038) | - |
| T03 | X05 | exit 0 (8c3d72599ccb) | - |
| T03 | X06 | exit 0 (2946d510f2d4) | - |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過全部差異，並把 README 的四張結果表與 X04、X05、X06 的原始輸出逐欄核對，數字一致。T03 的三項量測各只執行一次，沒有重跑挑選。獨立審查在交付後另行執行。

重要發現：批次負載開啟觀測比關閉快約 23%，三種開啟模式都一樣，且範圍與關閉時不重疊。這不合常理，代表有未控制的因素影響兩者的比較，見「未解決事項與限制」。

## 變更與偏差
- Commits：T01 `db75f60`、T02 `e3d3eec`、T03 `b224eb7`。
- Changed files: `test/perf/load/load.go`、`test/perf/observe_test.go`、`test/perf/baseline/main.go`、`test/perf/baseline/worker/main.go`、`test/perf/baseline_test.go`、`test/perf/readme_test.go`、`README.md`。
- Deviations: 無。
- Tests changed after RED: `test/perf/readme_test.go` 在第一次 GREEN 之後只調整 map 中三行的空格對齊，檢查項目、正規表示式與斷言都沒有改變，之後已重跑通過。

## 未解決事項與限制
- 效能目標（非通過條件）：
  - 關閉觀測時與修改前的差異在波動範圍內：未達到。單指令的配置次數由 41.55 增為 42.80（+3.0%），範圍不重疊；吞吐量與延遲沒有看到變差。差異包含 gRPC 升級，沒有分開量測，無法判斷來自哪一項。
  - 預設開啟時批次吞吐量下降不超過 5%：數字上達到（+23.6%），但可信度有限。
- 批次開啟觀測反而較快的原因未查證。可能是開啟後常駐的記憶體較多，使垃圾回收次數減少，掩蓋了觀測的成本；這只是推測。要確認須固定垃圾回收條件後重測，本次授權的量測指令不包含這項。
- 同一種模式連續量測 10 次才換下一種，沒有交錯執行，無法排除機器狀態漂移的影響。
- 沒有失敗的核准測試。沒有執行 `gofmt -l .`，因為它不在核准的指令內。
