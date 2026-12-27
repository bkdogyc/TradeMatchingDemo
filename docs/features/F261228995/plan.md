# [F261228995] Implementation Plan

## 目標與範圍
- BDD version: B2
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增 ADR，設計寫在本文件。
- 只改變「超長且未知的交易對名稱」在拒絕回報中的呈現。待送回報的計數與中斷時機由後續功能處理，本次不動。

## 技術方案
- `internal/server/server.go` 新增常數 `maxEchoedSymbolBytes = 64`。
- `submit` 處理被拒絕的指令時，若原因為 `REJECT_REASON_UNKNOWN_SYMBOL` 且 `len(symbol) > maxEchoedSymbolBytes`，傳給 `session.reject` 的名稱改為空字串。`len` 計算的就是 UTF-8 位元組數。
- 判斷依據是拒絕原因，不是單看長度。啟動時設定的長名稱交易對因其他原因被拒絕時，仍附上完整名稱（BR-003）。
- 必須在放進佇列之前就換掉名稱，不能等到產生回報訊息時才處理，否則佇列仍會保留原字串。
- 下單與撤單都先經過 `parse` 的交易對檢查，因此同一處修改即涵蓋兩者。
- `matching.proto` 的 `Report.symbol` 加上註解，說明未知名稱超過 64 位元組時留空，客戶端以 `client_ref` 對應。欄位與編號不變，用 X01 重新產生程式碼。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/server/server.go` | 超長的未知名稱不放進回報 | BR-001 |
| `api/matching/v1/matching.proto` 與產生的程式碼 | 只有註解 | 說明對外行為 |
| `internal/server/symbol_test.go` | 新增 | 驗收測試 |
| `internal/server/server_test.go` | `start` 可加入額外的交易對 | AC004 需要設定長名稱交易對 |

## 實作任務
### T01 — 拒絕回報不附上超長名稱
- Scenario IDs: AC001～AC004
- RED 準備：`server_test.go` 的 `start` 改為 `start(t *testing.T, extra ...string)`，把 `extra` 加入可交易的交易對。既有呼叫不需修改，其他測試內容不變。
- RED：新增 `TestLongSymbol`，每個情境一個 subtest，Scenario Outline 的每一列各自驗證。預期 AC001、AC003 與 AC002 名稱留空的各列失敗，因為目前會原樣附上名稱；其餘是必須維持的既有行為，會直接通過。
  - AC001：
    1. 觀察串流先掛出 BTC-USDT 賣單（價格 100、數量 5）與 ETH-USDT 賣單（價格 10、數量 1），並讀完受理回報。
    2. 執行數次 `runtime.GC()` 後記錄 `HeapAlloc`。多次執行是為了清掉 gRPC 的緩衝池。
    3. 另一條串流逐則送出 512 張訂單，每張名稱為內容不同的 1 MB 字串，完全不讀取。測試不得保留已送出的訊息。
    4. 該串流最後送出一張 ETH-USDT 買單（價格 10、數量 1）。觀察串流收到 ETH-USDT 成交回報，即代表前面 512 張都已處理完，不使用 sleep 判斷。
    5. 在該串流仍開啟時再次執行 GC，`HeapAlloc` 增加不得超過 64 MB。
    6. 第三條串流送出 BTC-USDT 買單（價格 100、數量 5），與原有賣單成交，雙方都收到成交回報。
    - 本情境的串流使用自己的 60 秒期限，不使用共用的 10 秒期限，避免 race 模式下傳輸 512 MB 時逾時。
  - AC002：比對完整的拒絕回報。名稱為 `DOGE-USDT`、64 與 65 個英文字母、22 個中文字，撤單另測 64 與 65 個英文字母。
  - AC003：同一則訊息送出三張訂單，拒絕回報與其他回報不保證先後，因此分開核對；最後再下一張有效訂單，確認串流可用。
  - AC004：加入 100 位元組的交易對名稱，完成一筆成交，核對每筆回報都是完整名稱。另送一張數量為 0 的訂單，確認拒絕回報也附上完整名稱（BR-003）。
- GREEN：依技術方案修改 `submit` 與 proto 註解，並執行 X01。
- Dependencies: 無

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| AC001～AC004 | T01 | gRPC（真實 TCP 連線） | `TestLongSymbol` |

## Tasks manifest
見 tasks.json。只有一個任務，模式為 new，沒有 ADR，timeout 300 秒。測試指令同時執行 `TestTrade` 與 `TestCancelOrder`，確認既有的拒絕行為不變。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`
- V03 `go test -race -count=1 ./internal/...`

## 風險、遷移與回復
- 依賴拒絕回報中名稱的客戶端，遇到超長名稱時會收到空字串，需改以 `client_ref` 對應。proto 欄位不變，既有客戶端不需重新產生程式碼。
- AC001 需傳輸 512 MB，會讓 `internal/server` 的測試變慢數秒。實作前的 RED 執行會暫時占用 512 MB 以上的記憶體。
- 沒有資料遷移；回復方式為還原 commit。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
