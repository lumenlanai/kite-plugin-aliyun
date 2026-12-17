package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"

	"github.com/lumenlanai/kite-plugin-aliyun/internal/aliyun"
	"github.com/lumenlanai/kite/pluginsdk/server"
)

//go:embed plugin.json
var manifestJSON []byte

func newPlugin(requester aliyun.Requester) (*server.Server, error) {
	var manifest struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifestJSON, &manifest); err != nil {
		return nil, err
	}
	return aliyun.New(manifest.Name, manifest.Version, requester)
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
