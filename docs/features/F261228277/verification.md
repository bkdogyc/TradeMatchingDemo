# F261228277 Verification Report

## 實作摘要
- `internal/server/session.go`：傳送端每次只從佇列取出一批（最多 1,024 筆），並以 `sending` 記錄正在送出的筆數，與佇列一起計入上限。
- `internal/server/limit_test.go`：新增 `TestPendingLimit`。AC001、AC002 以可控制阻塞的假串流驗證準確筆數，AC003 以真實 TCP 連線驗證。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B2 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261228277-AC001 | T01 | Passed |
| F261228277-AC002 | T01 | Passed |
| F261228277-AC003 | T01 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | AC001 失敗：已取出的回報不計入上限，第 10,001 筆不會中斷串流，等待串流結束逾時 | exit 1 (1a70f114e6e5) | exit 0 (5b00c8866c67) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (60e6e889933e) |
| V03 | go test -race -count=1 ./internal/... | Passed | exit 0 (33ab8da9f8ab) |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過全部程式與測試差異，沒有發現需要修正的缺陷。每次只取一批，因此不會有整份舊佇列與新佇列同時占用記憶體的情況。獨立審查在交付後另行執行。

## 變更與偏差
- Commit：T01 `b86e8b5`。
- Changed files: `internal/server/session.go`、`internal/server/limit_test.go`。
- Deviations: 無
- Tests changed after RED: 無

## 未解決事項與限制
- 沒有未執行或失敗的核准測試。
- 「未送出的回報從未超過 10,000 筆」由 AC001 以準確筆數驗證。AC003 經過真實網路，只能在中斷後推算，因此容許 1,000 筆的偵測誤差。
- 上限變嚴格後，正常讀取的客戶端在大量成交時會更早被中斷，由 F261228893 處理，兩者應一起上線。
- 已交給 gRPC 傳輸層的資料不計入上限，屬於核准的定義。
