package service

import (
	"context"
	"log/slog"
)

// LogRotator does nothing on Windows: the scheduled task does not write a log file.
type LogRotator struct{}

func NewLogRotator(string, *slog.Logger) *LogRotator { return &LogRotator{} }

func (*LogRotator) Rotate() (bool, error) { return false, nil }

func (*LogRotator) Run(ctx context.Context) error {
	<-ctx.Done()
	return nil
}
