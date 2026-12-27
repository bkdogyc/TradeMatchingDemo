# [F261228277] Implementation Plan

## 目標與範圍
- BDD version: B2
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增 ADR，設計寫在本文件。
- 只修正每條串流的計數方式。暫停處理指令的規則屬於 F261228893，本次不動。

## 技術方案
只改 `internal/server/session.go`：
- `session` 新增 `sending int`，記錄已取出、尚未送出的回報數，由 `mu` 保護。
- `take` 改為每次只從佇列前端取出一批，最多 `maxReportsPerResponse` 筆，並設定 `sending` 為該批筆數。呼叫 `take` 即代表上一批已成功送出，因此先把 `sending` 歸零；佇列為空時回傳空的批次。
- `queued` 的判斷改為 `len(pending) + sending > limit`。剛好等於上限時不中斷（BR-002）。
- `send` 收到通知後，重複「`take` → 轉成訊息 → `Send`」直到取得空批次。`Send` 失敗時直接返回，不再呼叫 `take`。

不一次取走整個佇列的原因：即使另外計數，已取走的大型 slice 在全部送完前都不會釋放，新的佇列又能再長到接近上限，記憶體仍會接近 2 倍。每次只取一批則沒有這個問題。

實作須注意：
- 取出後的 `pending` 是同一底層陣列的後段。`append` 只會寫入尾端之後，不會覆寫已取出的批次；容量用完時只複製仍在佇列中的回報，因此不會持續成長。
- 佇列取空時把 `pending` 設為 nil，釋放底層陣列。
- 呼叫 `Send` 前要先轉成 gRPC 訊息，且 `Send` 期間不再使用該批次，避免卡在流量控制時保留舊陣列。
- `Deliver` 與 `reject` 仍不得阻塞，`Send` 不得在持有 `mu` 時呼叫。
- 溢出與 `close` 的行為不變：丟棄佇列，之後的回報直接捨棄。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/server/session.go` | 分批取出，並計入正在送出的回報 | BR-001、BR-002 |
| `internal/server/limit_test.go` | 新增 | 驗收測試 |

## 實作任務
### T01 — 待送回報計入正在送出的部分
- Scenario IDs: AC001～AC003
- RED：新增 `TestPendingLimit`（`package server_test`），每個情境一個 subtest。預期 AC001 失敗，因為目前取出後就不計入上限，第 10,001 筆不會觸發中斷，測試等待串流結束時逾時。AC002 與 AC003 是必須維持的行為，可能直接通過。
- AC001、AC002 使用測試替身：
  - 自製實作 `grpc.BidiStreamingServer` 的假串流，直接傳給 `server.Trade`。它能由測試控制 `Send` 何時阻塞與放行，並通知測試「`Send` 已被呼叫」。這樣才能準確控制筆數，不受 gRPC 緩衝影響。
  - 假串流先分批掛出足量的 BTC-USDT 賣單，每批最多 1,000 張，收到該批的受理回報後才送下一批，之後讓 `Send` 阻塞。
  - 屬於該串流的新回報，一律由測試直接用 `matching.Engine.Submit` 送入買單、成交這些賣單來產生，買單使用另一個 `Sink`。不得用假串流自己的指令產生，因為 F261228893 會改變自身指令的處理方式。
  - 同一批的回報送達各 `Sink` 的順序不固定。要確認某批回報已進入佇列，須再送一張不會成交的訂單，等到它的受理結果。
  - AC001：
    1. 產生 4,000 筆，等到 `Send` 被呼叫並阻塞。
    2. 再產生 6,000 筆，確認 `Trade` 在 100 毫秒內沒有返回。
    3. 再產生 1 筆，`Trade` 必須返回 `ResourceExhausted`。
  - AC002：
    1. 在 `Send` 阻塞時累積 10,000 筆，放行後全部收到。
    2. 再次讓 `Send` 阻塞，先產生 1 筆並等到 `Send` 被呼叫，代表前一批已從計數中扣除，再產生 9,999 筆。
    3. 放行後核對 20,000 筆的成交編號依序遞增，沒有遺漏或重複，且 `Trade` 沒有返回。
- AC003 使用真實 TCP 連線：
  - 上限設為 10,000。慢速串流使用獨立連線與固定 64 KB 的接收視窗，掛出 30,000 張賣單並讀完受理回報後停止讀取。
  - 另一條串流每次送 100 張買單，讀完該批的受理與成交回報後才送下一批，直到送完 30,000 張。每批之後檢查慢速串流是否已結束，記錄首次發現結束時的累計成交數 F。
  - 之後讀取慢速串流到結束，狀態必須是 `ResourceExhausted`，讀到的成交回報數為 R。F − R 是未送出的筆數，必須大於 10,000 且不超過 11,000。多出的 1,000 筆是一批的大小與偵測結束的延遲。
  - 送買單的串流必須收到全部 30,000 張的受理與成交回報。
  - 兩條串流使用 60 秒期限，避免 race 模式下逾時。
- 所有等待都要有期限，除 AC001 第 2 步確認「沒有返回」外，不使用固定的等待時間。
- GREEN：依技術方案修改 `session`。
- Dependencies: 無

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| AC001、AC002 | T01 | `Server.Trade` 加假串流（含 race） | `TestPendingLimit` |
| AC003 | T01 | gRPC（真實 TCP 連線，含 race） | `TestPendingLimit` |

## Tasks manifest
見 tasks.json。只有一個任務，模式為 new，沒有 ADR，timeout 300 秒。測試指令同時執行 `TestSlowStreamIsTerminated`、`TestConcurrentStreams` 與 `TestTrade`，確認慢速串流中斷、併發一致性與分批傳送不變。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`
- V03 `go test -race -count=1 ./internal/...`

## 風險、遷移與回復
- 上限變得嚴格後，原本靠多出的額度勉強通過的大量回報會較早被中斷。F261228893 會接著讓正常讀取的客戶端不受影響。兩者應一起上線。
- 每批取出都要取得一次鎖，每 1,024 筆一次，影響可忽略。撮合核心不變。
- 沒有資料遷移；回復方式為還原 commit。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
