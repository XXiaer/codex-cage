//go:build cage_cloud

package main

import (
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

func verifyDriverAssets() error { return cage.ErrContainerOnly }

func runVMCommand(string, string, []string, []string, cage.Config, bool, bool) int {
	return fail(cage.ErrContainerOnly)
}
