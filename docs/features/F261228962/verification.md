# F261228962 Verification Report

## 實作摘要
- `internal/decimal`：128 位元定點數，整數 18 位加小數 20 位，不使用浮點數。
- `internal/matching`：`Book` 負責價格優先、同價 FIFO；`Engine` 為每個交易對配置一個 goroutine。
- `internal/server`：gRPC 雙向串流、格式檢查，以及每條串流有上限的待送回報佇列。
- `cmd/matching`：可啟動的服務，旗標為 `-listen` 與 `-symbols`。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B3 / Plan P2

- Change requests: 無

- Tests changed after RED: internal/matching/book_test.go

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261228962-AC001 | T02, T04, T05 | Passed |
| F261228962-AC002 | T02, T04 | Passed |
| F261228962-AC003 | T02, T04 | Passed |
| F261228962-AC004 | T02, T04 | Passed |
| F261228962-AC005 | T02, T04 | Passed |
| F261228962-AC006 | T02, T04 | Passed |
| F261228962-AC007 | T02, T04 | Passed |
| F261228962-AC008 | T03, T04 | Passed |
| F261228962-AC009 | T04 | Passed |
| F261228962-AC010 | T04 | Passed |
| F261228962-AC011 | T03, T05 | Passed |
| F261228962-AC012 | T04 | Passed |
| F261228962-AC013 | T05 | Passed |
| F261228962-AC014 | T01, T02, T04 | Passed |
| F261228962-AC015 | T02, T04 | Passed |
| F261228962-AC016 | T01, T02, T04 | Passed |
| F261228962-AC017 | T01, T02, T04 | Passed |
| F261228962-AC018 | T01, T02, T04 | Passed |
| F261228962-AC019 | T01, T02, T04 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | decimal 套件尚未實作，Decimal 與 Parse 未定義 | exit 1 (4e5b5c048ebd) | exit 0 (3e07cd01336b) | - |
| T02 | done | Book、Order、Event 尚未實作（undefined） | exit 1 (2b9238169f4f) | exit 0 (075b99476c01) | - |
| T03 | done | 尚未實作 Engine 與 NewEngine，測試套件編譯失敗 | exit 1 (fb0c80e9eab6) | exit 0 (2944fd82cadc) | - |
| T04 | done | internal/server 尚未實作，server.New 與 server.Config 不存在 | exit 1 (ba95a62f4536) | exit 0 (807886f2eda4) | - |
| T05 | done | 尚無 server.Config.MaxPendingReports 上限與 cmd/matching 的 run | exit 1 (b0e8746d3030) | exit 0 (63c241d866d1) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (00175242d1a7) |
| V03 | go test -race -count=1 ./internal/... | Passed | exit 0 (555eea28cb05) |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T04 | X01 | exit 0 (e3b0c44298fc) | api/matching/v1/matching.pb.go, api/matching/v1/matching_grpc.pb.go |
| T04 | X02 | exit 0 (e7ea14b3a76c) | go.mod, go.sum |
| T04 | X02 | exit 0 (e3b0c44298fc) | - |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過 decimal、book、engine、server、session 與服務程式的 production code，沒有發現需要修正的缺陷。獨立審查在交付後另行執行。

## 變更與偏差
- Commits：T01 `ea1e5a2`、T02 `42454ff`、T03 `7f40561`、T04 `109ecb6`、T05 `c5b7678`。
- Changed files: `go.mod`、`go.sum`、`api/matching/v1/`、`internal/decimal/`、`internal/matching/`、`internal/server/`、`cmd/matching/`。
- Deviations: Plan P1 的 T01 無法在 RED 階段建立 `go.mod`，因此沒有產出並被標為受阻。P2 只調整 T01 與 T04 在 RED 階段可寫的檔案，情境、測試標準與方案不變。
- Tests changed after RED:
  - `internal/matching/book_test.go`：只改了「AC004 多個價位亂序掛入仍由最佳價開始」中取出成交價的篩選條件，從「sink 為 taker」改為「訂單 ID 為本次新單」。原本的條件有誤：上一張 taker 買單剩餘 1 掛在 104，之後成為掛單方，它的成交回報也被算進新單，使 104 出現兩次。預期的成交價序列 `[104 99 98 97 96]` 沒有改變，production code 也沒有為此調整，因此沒有放寬行為要求。

## 未解決事項與限制
- 沒有未執行或失敗的核准測試。
- 每秒 100 萬筆成交尚未量測，由 F261228900 驗收。
- 待送回報上限以筆數計，不以位元組計；預設上限下，單一慢速串流仍可能占用數十 MB 記憶體。
- `Engine` 每批都會建立新的 map 與 slice，屬於 F261228900 可能調校的地方。
- 狀態只在記憶體中，服務停止後委託簿即消失，且沒有身分驗證，皆為核准的範圍限制。
