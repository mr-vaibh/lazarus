//go:build darwin

package main

import "github.com/mr-vaibh/lazarus/internal/platform/darwin"

func procArgv(pid int) ([]string, error) { return darwin.Procs{}.Args(pid) }
func clone(src, dst string) error        { return darwin.Cloner{}.Clone(src, dst) }
