//go:build integration

package main

import (
	"testing"

	"github.com/repoorbit/repoorbit/backend/cmd/internal/processtest"
)

func TestProcess(t *testing.T) {
	processtest.Check(t, func(string) { main() })
}
