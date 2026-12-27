// Command matching 啟動限價單撮合的 gRPC 服務。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"google.golang.org/grpc"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
	"tradematching/internal/server"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run 啟動服務直到 ctx 取消。開始監聽後在 stdout 輸出實際位址。
// 委託簿只在記憶體中，返回後即消失。
func run(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("matching", flag.ContinueOnError)
	listen := flags.String("listen", "127.0.0.1:50051", "監聽位址")
	symbols := flags.String("symbols", "", "可交易的交易對，以逗號分隔（必填）")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *symbols == "" {
		return errors.New("matching: 必須以 -symbols 指定交易對")
	}

	engine, err := matching.NewEngine(strings.Split(*symbols, ","))
	if err != nil {
		return err
	}
	// 先停止 gRPC 服務，再關閉引擎。
	defer engine.Close()

	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	grpcServer := grpc.NewServer()
	matchingv1.RegisterMatchingServiceServer(grpcServer, server.New(engine, server.Config{}))
	// 串流在客戶端取消前不會結束，所以用 Stop 而不是 GracefulStop。
	defer grpcServer.Stop()

	if _, err := fmt.Fprintf(stdout, "listening on %s\n", listener.Addr()); err != nil {
		listener.Close()
		return err
	}
	served := make(chan error, 1)
	go func() { served <- grpcServer.Serve(listener) }()

	select {
	case <-ctx.Done():
		return nil
	case err := <-served:
		return err
	}
}
