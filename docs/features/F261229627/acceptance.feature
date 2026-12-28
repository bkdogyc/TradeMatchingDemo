@F261229627
Feature: 匯出請求追蹤並與記錄關聯
  營運方需要還原單一請求在各階段的經過，並能從記錄找到對應的追蹤。

  @F261229627-AC001
  Scenario: 每則請求各有一條包含階段的追蹤
    Given 服務開啟觀測並取樣所有請求
    When 一條串流依序送出一則賣單請求與一則可與它成交的買單請求，並讀完回報
    Then 兩則請求各產生一條追蹤，追蹤編號不同
    And 每條追蹤的根 span 為 trade.request，底下有 validate、queue、match、deliver 與 send
    And 沒有 backpressure span
    And 所有階段 span 的時間都落在根 span 之內
    And span 附有交易對與指令數，且不含價格、數量與 client_ref

  @F261229627-AC002
  Scenario: 客戶端讀取太慢時，追蹤包含暫停的階段
    Given 服務開啟觀測並取樣所有請求
    When 客戶端送出會產生大量回報的請求，停止讀取使服務暫停，之後恢復並讀完回報
    Then 該請求的追蹤有 backpressure span，長度與實際暫停的時間相符

  @F261229627-AC003
  Scenario: 連結到客戶端的追蹤
    Given 服務開啟觀測並取樣所有請求
    When 客戶端開啟串流時帶有自己的 traceparent，並送出一則請求
    Then 該請求的追蹤編號與客戶端的不同
    And 根 span 連結到客戶端的追蹤

  @F261229627-AC004
  Scenario: 串流中斷時追蹤仍然完整
    Given 服務開啟觀測並取樣所有請求
    When 客戶端送出會產生大量回報的請求後停止讀取，直到串流被中斷
    Then 該請求的所有 span 都已結束
    And 根 span 標示為錯誤

  @F261229627-AC005
  Scenario Outline: 取樣比例可設定，且不影響慢請求記錄
    Given 服務開啟觀測，慢請求門檻為 1 奈秒，取樣設定為 <設定>
    When 一條串流完成 1000 則請求
    Then 產生的追蹤數為 <追蹤數>
    And stderr 有慢請求的記錄

    Examples:
      | 設定     | 追蹤數              |
      | 未設定   | 多於 0 且少於 50 條 |
      | 全部取樣 | 1000 條             |
      | 不取樣   | 0 條                |

  @F261229627-AC006
  Scenario: 記錄可對應到追蹤
    Given 服務開啟觀測並取樣所有請求，慢請求門檻為 1 奈秒
    When 一條串流完成一則請求後，服務停止
    Then stderr 的慢請求記錄附有該請求的 trace_id 與 span_id
    And 收集端收到同一筆記錄，並關聯到相同的 trace_id 與 span_id
    And 收集端也收到該請求的追蹤，以及服務與串流的記錄

  @F261229627-AC007
  Scenario: 分成很多段的請求只保留前面的階段 span
    Given 服務開啟觀測並取樣所有請求
    When 一則請求分成超過 32 段處理並完成
    Then 追蹤只包含前 32 段的階段 span，根 span 標示已截斷
    And 該請求記錄中的耗時與成交筆數仍涵蓋所有段落

  @F261229627-AC008
  Scenario: 匯出失敗的訊息不會再送往收集端
    Given 服務開啟觀測，收集端拒絕所有追蹤但接受記錄
    When 一條串流完成一則被取樣的請求，且追蹤匯出失敗
    Then stderr 有匯出失敗的訊息
    And 收集端收到的記錄中沒有匯出失敗的訊息
    And 下單方仍收到完整的回報

  @F261229627-AC009
  Scenario: 關閉觀測時不產生追蹤與外送記錄
    Given 環境已設定收集端位址並要求全部取樣，但服務沒有開啟觀測
    When 客戶端帶著 traceparent 開啟串流並下單成交，之後服務停止
    Then 收集端沒有收到任何連線
    And stderr 仍有服務與串流的記錄，且不含 trace_id
