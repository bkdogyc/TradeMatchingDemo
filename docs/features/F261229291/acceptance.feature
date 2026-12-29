@F261229291
Feature: 超量中斷時的指標不漏記
  營運方需要在串流因待送回報超過上限而中斷時，仍能取得撮合核心實際處理量的指標。

  Background:
    Given 服務開啟觀測，每條串流待送回報上限為 1 筆
    And 一張限價賣單已掛在委託簿
    And 撮合在送出回報給下單方之後、回報處理結果之前暫停

  @F261229291-AC001
  Scenario: 處理中的批次在中斷後仍計入指標
    When 下單方送出可與該賣單成交的 1 張限價買單，受理與成交回報超過上限
    And 撮合繼續
    Then 下單方收到狀態 ResourceExhausted
    And 串流結束時指標含限價指令數 1 與成交筆數 1
    And validate、queue、match、deliver、send 各有一個耗時樣本
    And 該請求的記錄標示未完成，成交筆數為 1

  @F261229291-AC002
  Scenario: 中斷後尚未處理的訂單不計入
    When 下單方在一則訊息送出 2 張限價買單，第 1 張的受理與成交回報超過上限
    And 撮合繼續
    Then 下單方收到狀態 ResourceExhausted
    And 串流結束時指標含限價指令數 1 與成交筆數 1
    And validate、queue、match、deliver 各有一個耗時樣本，沒有 send 樣本
    And 該請求的記錄標示未完成，成交筆數為 1
