//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
)

func managedPath() string        { return filepath.Join(os.Getenv("SystemRoot"), "System32") }
func managedProcess(c *exec.Cmd) { c.Env = append(c.Env, "SystemRoot="+os.Getenv("SystemRoot")) }
