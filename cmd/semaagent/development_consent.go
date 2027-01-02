package main

import (
	"context"
	"encoding/json"

	"github.com/PavluninVladimir/sema-agent/internal/desk"
)

const studioPermissionMethod = "studio/permission"

type studioPermissionArgs struct {
	Client   string `json:"client"`
	Path     string `json:"path"`
	Action   string `json:"action"`
	Deadline int64  `json:"deadline"`
}

func requestStudioPermission(ctx context.Context, socket string, params studioPermissionArgs) bool {
	ctx, cancel := context.WithTimeout(ctx, desk.PermissionTimeout)
	defer cancel()
	if ctx.Err() != nil {
		return false
	}
	deadline, _ := ctx.Deadline()
	params.Deadline = deadline.UnixMilli()
	raw, err := json.Marshal(params)
	if err != nil {
		return false
	}
	conn, err := dialLocal(socket)
	if err != nil {
		return false
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, conn.Close)
	defer stop()
	reply, err := conn.ask(request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: studioPermissionMethod, Params: raw})
	return err == nil && ctx.Err() == nil && reply.Error == nil && reply.Result == true
}
