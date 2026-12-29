// Command baseline 比較目前版本（關閉觀測）與加入觀測前版本的效能。
//
//	go run ./test/perf/baseline
//
// 修改前的版本以 git archive 解開到系統暫存目錄，不改變工作目錄與 Git 狀態。
// 兩個版本使用相同的負載與量測程式，各自以自己的 go.mod 編譯。
package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"tradematching/test/perf/load"
)

// baseCommit 是加入觀測功能前的版本。
const baseCommit = "f46a9bb"

// copied 是要複製到修改前版本的目錄。
var copied = []string{"test/perf/load", "test/perf/baseline/worker"}

// version 是一個待比較的版本。
type version struct {
	name, label    string // name 用於表格，label 用於進度
	source, binary string
}

func main() {
	rounds := flag.Int("rounds", 10, "每個版本與負載的量測次數")
	duration := flag.Duration("duration", time.Second, "每次量測的大約時間")
	flag.Parse()
	if *rounds < 1 || *duration <= 0 {
		fmt.Fprintln(os.Stderr, "-rounds 與 -duration 必須大於 0")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := compare(ctx, *rounds, *duration)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "比較失敗：", err)
		os.Exit(1)
	}
}

// command 建立可中斷的子行程。中斷時先送中斷訊號，讓 go build 自行收尾。
func command(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// output 執行指令並回傳標準輸出，錯誤訊息包含標準錯誤。
func output(cmd *exec.Cmd) ([]byte, error) {
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s：%w\n%s", strings.Join(cmd.Args, " "), err, stderr.String())
	}
	return out, nil
}

func compare(ctx context.Context, rounds int, duration time.Duration) (err error) {
	out, err := output(command(ctx, "", "git", "rev-parse", "--show-toplevel"))
	if err != nil {
		return err
	}
	root := strings.TrimSpace(string(out))
	if _, err := output(command(ctx, root, "git", "cat-file", "-e", baseCommit+"^{commit}")); err != nil {
		return fmt.Errorf("找不到修改前版本 %s，比較需要完整的 Git 歷史：%w", baseCommit, err)
	}

	temp, err := os.MkdirTemp("", "tradematching-baseline-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(temp)) }()

	versions := []version{
		{name: "修改前", label: "修改前", source: filepath.Join(temp, "source")},
		{name: "目前（關閉觀測）", label: "目前", source: root},
	}
	if err := extract(ctx, root, versions[0].source); err != nil {
		return fmt.Errorf("取得修改前的版本：%w", err)
	}
	for i := range versions {
		v := &versions[i]
		v.binary = filepath.Join(temp, fmt.Sprintf("worker%d", i))
		build := command(ctx, v.source, "go", "build", "-buildvcs=false", "-o", v.binary, "./test/perf/baseline/worker")
		// GOTMPDIR 讓編譯的中間檔一併隨暫存目錄刪除。
		build.Env = append(os.Environ(), "GOWORK=off", "GOTMPDIR="+temp)
		if _, err := output(build); err != nil {
			return fmt.Errorf("編譯%s版本：%w", v.label, err)
		}
	}

	loads := []load.Load{load.Single, load.Batch}
	results := map[string][]load.Result{} // 以「版本/負載」為鍵
	for round := range rounds {
		for _, l := range loads {
			// 逐輪交換先後順序，抵銷執行順序的影響。
			for i := range versions {
				v := versions[(round+i)%len(versions)]
				fmt.Fprintf(os.Stderr, "第 %d／%d 輪 %s %s\n", round+1, rounds, l.Name, v.label)
				out, err := output(command(ctx, temp, v.binary, "-load", l.Name, "-duration", duration.String()))
				if err != nil {
					return fmt.Errorf("量測%s版本：%w", v.label, err)
				}
				var result load.Result
				if err := json.Unmarshal(out, &result); err != nil {
					return fmt.Errorf("解析%s版本的結果：%w", v.label, err)
				}
				key := v.name + "/" + l.Name
				results[key] = append(results[key], result)
			}
		}
	}
	printResults(os.Stdout, versions, loads, results)
	return nil
}

// extract 把 baseCommit 解開到 dir，再放入目前的負載與量測程式。
func extract(ctx context.Context, root, dir string) error {
	archive, err := output(command(ctx, root, "git", "archive", "--format=tar", baseCommit))
	if err != nil {
		return err
	}
	target, err := makeRoot(dir)
	if err != nil {
		return err
	}
	defer target.Close()
	for reader := tar.NewReader(bytes.NewReader(archive)); ; {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			return err
		}
		if err := writeFile(target, header.Name, content); err != nil {
			return err
		}
	}

	for _, from := range copied {
		files, err := filepath.Glob(filepath.Join(root, from, "*.go"))
		if err != nil {
			return err
		}
		if len(files) == 0 {
			return fmt.Errorf("%s 沒有程式檔", from)
		}
		for _, file := range files {
			content, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			if err := writeFile(target, filepath.Join(from, filepath.Base(file)), content); err != nil {
				return err
			}
		}
	}
	return nil
}

// makeRoot 建立 dir 並限制之後的寫入都在其中。
func makeRoot(dir string) (*os.Root, error) {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

func writeFile(root *os.Root, name string, content []byte) error {
	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	return root.WriteFile(name, content, 0o600)
}

// printResults 把各版本的中位數、範圍與差異印成 Markdown 表格。
func printResults(w io.Writer, versions []version, loads []load.Load, results map[string][]load.Result) {
	columns := []struct {
		title, format string
		value         func(load.Result) float64
	}{
		{"每秒指令數", "%.0f", func(r load.Result) float64 { return r.Rate }},
		{"p50（ms）", "%.3f", func(r load.Result) float64 { return r.P50.Seconds() * 1000 }},
		{"p99（ms）", "%.3f", func(r load.Result) float64 { return r.P99.Seconds() * 1000 }},
		{"配置次數／指令", "%.2f", func(r load.Result) float64 { return r.Allocs }},
		{"位元組／指令", "%.1f", func(r load.Result) float64 { return r.Bytes }},
	}
	summarize := func(results []load.Result, value func(load.Result) float64) load.Summary {
		values := make([]float64, len(results))
		for i, r := range results {
			values[i] = value(r)
		}
		return load.Summarize(values)
	}

	for _, l := range loads {
		fmt.Fprintf(w, "\n每則請求 %d 個指令：中位數（最小～最大），百分比為中位數相對於修改前的差異\n\n| 版本 |", l.Commands)
		for _, column := range columns {
			fmt.Fprintf(w, " %s |", column.title)
		}
		fmt.Fprintf(w, " 次數 |\n|%s\n", strings.Repeat("---|", len(columns)+2))
		base := results[versions[0].name+"/"+l.Name]
		for i, v := range versions {
			measured := results[v.name+"/"+l.Name]
			fmt.Fprintf(w, "| %s |", v.name)
			for _, column := range columns {
				s := summarize(measured, column.value)
				fmt.Fprintf(w, " "+column.format+"（"+column.format+"～"+column.format+"）", s.Median, s.Min, s.Max)
				if i > 0 {
					fmt.Fprintf(w, " %+.1f%%", load.Diff(summarize(base, column.value).Median, s.Median))
				}
				fmt.Fprint(w, " |")
			}
			fmt.Fprintf(w, " %d |\n", len(measured))
		}
	}
	fmt.Fprintf(w, "\n修改前版本：%s。\n", baseCommit)
	fmt.Fprintf(w, "\n環境：%s、%s/%s、%d CPU、%s\n",
		runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), time.Now().Format(time.DateOnly))
}
