//go:build linux

package main

import "github.com/mr-vaibh/lazarus/internal/platform/linux"

func procArgv(pid int) ([]string, error) { return linux.Procs{}.Args(pid) }
func clone(src, dst string) error        { return linux.Cloner{}.Clone(src, dst) }
func procParent(pid int) (int, error)    { return linux.Procs{}.Parent(pid) }
func procAlive(pid int) bool             { return linux.Procs{}.Alive(pid) }
