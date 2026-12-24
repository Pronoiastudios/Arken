package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"harness/tools"
)

type permissionGate struct {
	in          *bufio.Scanner
	out         io.Writer
	interactive bool
	yolo        bool
	session     map[string]bool
}

func newPermissionGate(in *bufio.Scanner, out io.Writer, interactive bool) *permissionGate {
	return &permissionGate{
		in:          in,
		out:         out,
		interactive: interactive,
		session:     map[string]bool{},
	}
}

func (g *permissionGate) setYolo(on bool) { g.yolo = on }

func (g *permissionGate) Check(_ context.Context, tool string, args json.RawMessage) bool {
	if !g.interactive {
		return false
	}
	if g.yolo {
		return true
	}
	if g.session[tool] {
		return true
	}
	fmt.Fprintf(g.out, "[permission] %s wants to %s\n", tool, tools.DescribeCall(tool, args))
	choices := "(o)nce / (s)ession / (n)o: "
	fmt.Fprintf(g.out, "allow? %s", choices)
	if !g.in.Scan() {
		fmt.Fprintln(g.out)
		return false
	}
	answer := strings.ToLower(strings.TrimSpace(g.in.Text()))
	switch {
	case answer == "o" || answer == "y" || answer == "once":
		return true
	case answer == "s" || answer == "session":
		g.session[tool] = true
		return true
	default:
		return false
	}
}
