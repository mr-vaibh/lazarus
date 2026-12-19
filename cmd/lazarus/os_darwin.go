//go:build darwin

package main

import "github.com/mr-vaibh/lazarus/internal/platform/darwin"

func procArgv(pid int) ([]string, error) { return darwin.Procs{}.Args(pid) }
func clone(src, dst string) error        { return darwin.Cloner{}.Clone(src, dst) }
func procParent(pid int) (int, error)    { return darwin.Procs{}.Parent(pid) }
func procAlive(pid int) bool             { return darwin.Procs{}.Alive(pid) }
