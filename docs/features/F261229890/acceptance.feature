@F261229890
Feature: 各階段耗時與慢請求記錄
  營運方需要知道一則請求的時間花在哪個階段，並在不需要時完全關閉量測。

  @F261229890-AC001
  Scenario: 開啟觀測後，每則請求都列出各階段耗時
    Given 服務開啟觀測，記錄層級為 debug
    When 一條串流在同一則請求送出一張賣單、一張可與它成交的買單與一張數量為 0 的訂單，並讀完回報
    Then stderr 有一行該請求的 Debug 記錄，含串流編號、指令數 3、拒絕數 1 與成交筆數 1
    And 記錄列出 validate、backpressure、queue、match、deliver、send 的耗時與總時間
    And backpressure 為 0，其餘階段的耗時都不是負數且不超過總時間
    And 記錄不含價格、數量與 client_ref

  @F261229890-AC002
  Scenario Outline: 依門檻判斷慢請求
    Given 服務開啟觀測，慢請求門檻為 <門檻>
    When 一條串流送出一則請求並立即讀完回報
    Then stderr <結果>慢請求的 Warn 記錄

    Examples:
      | 門檻   | 結果 |
      | 1 奈秒 | 有   |
      | 1 小時 | 沒有 |

  @F261229890-AC003
  Scenario: 客戶端讀取太慢時，指出最慢的是等待客戶端的階段
    Given 服務開啟觀測，慢請求門檻為 100 毫秒
    When 客戶端送出會產生大量回報的請求，停止讀取使服務暫停至少 500 毫秒，之後恢復並讀完回報
    Then 該請求的 Warn 記錄中 backpressure 至少為 400 毫秒
    And slowest_phase 是耗時最長的階段

  @F261229890-AC004
  Scenario: 連續的慢請求不會洗版
    Given 服務開啟觀測，慢請求門檻為 1 奈秒
    When 一條串流在 1 秒內完成 50 則請求，並在 1 秒後再完成一則
    Then 前 50 則只留下一行慢請求記錄
    And 之後的慢請求記錄附上略過的筆數 49

  @F261229890-AC005
  Scenario: 串流中斷時，未完成的請求也留下記錄
    Given 服務開啟觀測，慢請求門檻為 100 毫秒
    When 客戶端送出會產生大量回報的請求後停止讀取，直到串流被中斷
    Then stderr 有該請求的 Warn 記錄，標示未完成並附各階段耗時

  @F261229890-AC006
  Scenario: 預設關閉時不量測也不影響結果
    Given 服務以預設設定啟動，另一個服務開啟觀測
    When 對兩個服務依序送出相同的下單、成交、撤單與無效指令
    Then 兩者的回報內容與順序完全相同
    And 預設設定的服務沒有量測任何階段的時間，也沒有逐請求與慢請求的記錄

  @F261229890-AC007
  Scenario Outline: 無效的慢請求門檻使服務無法啟動
    When 營運方以慢請求門檻 <門檻> 啟動服務
    Then 服務沒有開始監聽，並回報門檻必須大於 0

    Examples:
      | 門檻 |
      | 0s   |
      | -1s  |

  @F261229890-AC008
  Scenario: 未知交易對的名稱不寫入記錄
    Given 服務開啟觀測，記錄層級為 debug
    When 一條串流送出交易對為 DOGE-USDT 的訂單，而該交易對不在可交易清單
    Then 該請求的記錄顯示拒絕數 1
    And stderr 沒有出現 DOGE-USDT
