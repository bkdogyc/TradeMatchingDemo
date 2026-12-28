@F261229815
Feature: 匯出耗時與計數指標
  營運方需要全量統計的指標，以看出整體慢在哪個階段，且收集端的狀況不得影響撮合。

  @F261229815-AC001
  Scenario: 收集端收到各階段耗時與計數
    Given 服務開啟觀測並指向一個收集端，可交易的交易對為 BTC-USDT
    When 一條串流送出一張限價賣單、一張與它完全成交的市價買單、一張撤銷不存在訂單的撤單與一張數量為 0 的訂單，並讀完回報
    And 服務停止
    Then 收集端收到 BTC-USDT 的有效指令數：限價單 1、市價單 1、撤單 1
    And BTC-USDT 的成交筆數為 1
    And 拒絕數依原因為：找不到訂單 1、無效的數量 1
    And 請求總時間的樣本數等於請求數
    And 除了沒有發生的 backpressure，每個階段都有耗時樣本
    And queue、match、deliver 的樣本附有交易對 BTC-USDT

  @F261229815-AC002
  Scenario: 可查詢開啟中的串流數與佇列長度
    Given 服務開啟觀測，可交易的交易對為 BTC-USDT 與 ETH-USDT
    When 開啟 3 條串流後結束其中 1 條
    Then 開啟中的串流數為 2
    And BTC-USDT 與 ETH-USDT 各有一個佇列長度的數值

  @F261229815-AC003
  Scenario: 未知交易對的名稱不會成為指標屬性
    Given 服務開啟觀測，可交易的交易對為 BTC-USDT
    When 一條串流送出 100 張交易對名稱各不相同的未知交易對訂單
    Then 拒絕數中「未知的交易對」為 100，且只有一組時間序列
    And 所有指標的屬性都沒有出現這些名稱

  @F261229815-AC004
  Scenario: 耗時分布能分辨微秒到秒
    Given 服務開啟觀測
    When 分別有耗時 2 微秒、200 微秒、20 毫秒與 2 秒的階段樣本
    Then 四個樣本落在不同的區間
    And 區間的分界由 1 微秒起，到 10 秒為止

  @F261229815-AC005
  Scenario: 關閉觀測時沒有對外連線
    Given 環境已設定收集端位址，但服務沒有開啟觀測
    When 一條串流下單成交後，服務停止
    Then 收集端沒有收到任何連線

  @F261229815-AC006
  Scenario Outline: 收集端異常時不影響撮合與停止服務
    Given 服務開啟觀測，但收集端<狀況>
    When 一條串流送出一張賣單與一張可與它成交的買單
    Then 下單方收到兩張訂單的受理與成交回報
    And 要求服務停止後，服務在 10 秒內正常結束
    And 匯出失敗的訊息只出現在 stderr

    Examples:
      | 狀況             |
      | 無法連線         |
      | 接受連線但不回應 |

  @F261229815-AC007
  Scenario Outline: 服務名稱可設定
    Given 環境變數 OTEL_SERVICE_NAME <設定>
    When 服務開啟觀測並匯出指標
    Then 收集端收到的服務名稱為 <名稱>

    Examples:
      | 設定            | 名稱          |
      | 未設定          | tradematching |
      | 為 matching-dev | matching-dev  |
