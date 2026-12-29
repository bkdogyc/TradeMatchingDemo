// Command worker 在自己的行程內啟動服務與客戶端，量測一種負載並以 JSON 輸出結果。
//
// 由 test/perf/baseline 執行；本程式也會複製到修改前的版本編譯，所以只能使用當時就有的 API。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"tradematching/test/perf/load"
)

// warmup 是量測前先送出、不計入結果的指令數，同時用來估計量測所需的指令數。
const warmup = 8192

func main() {
	name := flag.String("load", load.Single.Name, "負載：single 或 batch")
	duration := flag.Duration("duration", time.Second, "量測的大約時間")
	flag.Parse()
	if err := run(*name, *duration); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(name string, duration time.Duration) error {
	var selected load.Load
	switch name {
	case load.Single.Name:
		selected = load.Single
	case load.Batch.Name:
		selected = load.Batch
	default:
		return fmt.Errorf("不支援的負載 %q", name)
	}
	service, err := load.Start(nil)
	if err != nil {
		return err
	}
	defer service.Stop()
	client, err := load.Dial(service.Address(), selected)
	if err != nil {
		return err
	}
	defer client.Close()

	estimate, err := client.Run(warmup)
	if err != nil {
		return fmt.Errorf("暖機失敗：%w", err)
	}
	result, err := client.Run(int(estimate.Rate * duration.Seconds()))
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
