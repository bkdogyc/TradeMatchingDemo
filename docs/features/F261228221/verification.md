# F261228221 Verification Report

## 實作摘要
- 每個交易對重複使用事件暫存空間，不再每批新建 map 與 slice；留用的容量合計最多 16,384 筆事件。
- 每個委託簿重複使用掛單與價位物件，最多各留用 4,096 與 1,024 個，歸還時清為零值。
- 改善前（已改用 int64）實測每筆成交 1.17 次配置、570.9 位元組。改善後通過每筆不超過 0.05 次、64 位元組的門檻。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B2 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261228221-AC001 | T01 | Passed |
| F261228221-AC002 | T01 | Passed |
| F261228221-AC003 | T01 | Passed |
| F261228221-AC004 | T01 | Passed |
| F261228221-AC005 | T01 | Passed |
| F261228221-AC006 | T01 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | TestAllocation 的每筆成交配置次數與位元組數超過門檻 | exit 1 (9b50ab643138) | exit 0 (efefe103f630) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (80f1b17281e5) |
| V03 | go test -race -count=1 ./internal/... | Passed | exit 0 (395db1821819) |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過全部 production code 與新測試，沒有發現需要修正的問題。獨立審查在交付後另行執行。

## 變更與偏差
- Commit：T01 `dadba0e`。
- Changed files: `internal/matching/book.go`、`internal/matching/engine.go`、`internal/matching/reuse_test.go`、`internal/server/reuse_test.go`、`test/perf/alloc_test.go`。
- Deviations: 無。
- 第一次 RED 同時出現 `TestReleaseSink` 的測試資料錯誤（撤銷筆數），修正後重新取得 RED，只剩 `TestAllocation` 因超過門檻而失敗。
- Tests changed after RED: 無

## 未解決事項與限制
- 沒有未執行或失敗的核准測試。
- 改善後的實際數字只在 `-v` 模式顯示，核准指令不含 `-v`，因此沒有記錄。可執行 `go test -count=1 -v ./test/perf -run TestAllocation` 查看。
- 訂單 ID 索引在大量掛單撤銷後不會縮小，這是既有行為，AC005 的量測已包含。
- gRPC 訊息與待送回報佇列的配置不在本功能範圍，端到端的降幅會小於核心。
