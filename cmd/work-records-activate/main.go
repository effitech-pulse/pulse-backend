package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/config"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

func main() {
	if e := run(); e != nil {
		slog.Error("work activation failed", "error_code", "operation_failed")
		os.Exit(1)
	}
}
func run() error {
	var in struct {
		RequestID string `json:"request_id"`
		Mode      string `json:"mode"`
	}
	dec := json.NewDecoder(io.LimitReader(os.Stdin, 4096))
	dec.DisallowUnknownFields()
	if e := dec.Decode(&in); e != nil {
		return e
	}
	var extra any
	if e := dec.Decode(&extra); e != io.EOF {
		return io.ErrUnexpectedEOF
	}
	cfg, e := config.Load()
	if e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, e := postgres.Open(ctx, cfg)
	if e != nil {
		return e
	}
	defer pool.Close()
	v, e := postgres.New(pool).SetWorkActivation(ctx, in.RequestID, in.Mode)
	if e != nil {
		return e
	}
	slog.Info("work activation updated", "mode", v.Mode, "generation", v.Generation, "activation_id", v.ActivationID)
	return nil
}
