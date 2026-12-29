# F261229473 Verification Report

## 實作摘要
- 期限到或收到第二次訊號時，若還有處理中的訊息，`Abandon` 讓接收端放棄尚未處理的指令；`stopGracefully` 最多再等 1 秒，之後才強制中斷。
- 訊息被放棄的串流送完回報後，以 `UNAVAILABLE`「服務停止，指令未處理完」結束；結束記錄的原因仍是「服務停止」。
- Warn 記錄的 `streams` 改用 `Interrupted`，包含訊息被放棄但已結束的串流。
- README、`matching.proto` 與產生的註解已更新；第二次訊號仍會送出觀測資料，已補測試。
- Commit：`ad5f35a`（T01）、`0d1f3bc`（T02）。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: cmd/matching/wrapup_test.go

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229473-AC001 | T01 | Passed |
| F261229473-AC002 | T01 | Passed |
| F261229473-AC003 | T01 | Passed |
| F261229473-AC004 | T02 | Passed |
| F261229473-AC005 | T02 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | 期限到或第二次訊號時直接強制中斷，閒置串流收不到「服務停止」，被放棄的串流也沒有「服務停止，指令未處理完」狀態 | exit 1 (c88254b1985b) | exit 0 (4464a6a48447) | - |
| T02 | done | README、proto 與產生的程式碼尚未有 AC005 要求的停止說明 | exit 1 (59c3cecbf229) | exit 0 (91d0c79631ac) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (2e891b673012) |
| V03 | go test -race -count=1 ./internal/... ./cmd/... | Passed | exit 0 (c19ead3afc14) |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T02 | X01 | exit 0 (e3b0c44298fc) | api/matching/v1/matching_grpc.pb.go |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已檢視兩個任務的完整差異，沒有發現需要修正的問題。放棄標記在解除訊息登記之前設定，已排入引擎的批次仍會等到撮合完成。獨立審查在交付後進行，結果見 controller status。

## 變更與偏差
- Changed files: `internal/server/server.go`、`internal/server/session.go`、`cmd/matching/main.go`、`cmd/matching/wrapup_test.go`、`cmd/matching/stop_docs_test.go`、`README.md`、`api/matching/v1/matching.proto`、`api/matching/v1/matching_grpc.pb.go`
- Deviations: 無。`matching.pb.go` 在授權範圍內，但重新產生後內容不變。
- Tests changed after RED: `cmd/matching/wrapup_test.go`。依 GREEN 第一次失敗的紀錄，原本的檢查把慢速串流必有的「暫停處理指令」Warn 也當成強制中斷記錄而失敗。最後版本以 `expectOneForced` 只篩選強制中斷記錄，仍要求恰有一行、層級為 Warn 且 `streams=1`，沒有放寬行為要求。

## 未解決事項與限制
- 收尾只有 1 秒。待送回報很多或機器負載很高時，其他串流仍可能來不及送完而被強制中斷。
- AC002、AC003 以較小的待送上限（10,000 筆）直接組出服務測試；預設上限的回報在 race 檢查下無法於 1 秒內讀完。
- 停止最久的時間變成停止期限加 1 秒。預設值下超過 Docker 預設的 10 秒寬限期，部署時需調整寬限期或 `-shutdown-timeout`。
- `CLAUDE.md` 的停止流程說明仍是舊的。它是流程保護的檔案，Goal 完成後另行更新。
- 既有的 `TestServerMetrics/F261229815-AC001` 會偶發失敗（見 F261229095 的 verification.md），本次最終驗收沒有發生。
