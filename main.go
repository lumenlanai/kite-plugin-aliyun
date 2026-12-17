package main

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/signal"

	"github.com/lumenlanai/kite-plugin-aliyun/internal/aliyun"
	"github.com/lumenlanai/kite/pluginsdk/server"
)

//go:embed plugin.json
var manifestJSON []byte

func newPlugin(requester aliyun.Requester) (*server.Server, error) {
	return aliyun.New(manifestJSON, requester)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	plugin, err := newPlugin(nil)
	if err == nil {
		err = plugin.ServeStdio(ctx, os.Stdin, os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
