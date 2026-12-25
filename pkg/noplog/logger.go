package noplog

import (
	"context"
	"log/slog"
)

type handler struct{}

func (handler) Enabled(_ context.Context, _ slog.Level) bool  { return false }
func (handler) Handle(_ context.Context, _ slog.Record) error { return nil }
func (h handler) WithAttrs(_ []slog.Attr) slog.Handler        { return h }
func (h handler) WithGroup(_ string) slog.Handler             { return h }

// Logger returns a no-operation [slog.Logger].
func Logger() *slog.Logger {
	return slog.New(handler{})
}
