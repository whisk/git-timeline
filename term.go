package main

import (
	"io"
	"os"
	"strconv"
	"strings"
)

// detectTerminalWidth returns the detected terminal column width for w,
// falling back to $COLUMNS, or 0 if unknown (non-TTY / pipe).
func detectTerminalWidth(w io.Writer) int {
	if f, ok := w.(*os.File); ok {
		if cols := fdTermWidth(f.Fd()); cols > 0 {
			return cols
		}
	}
	if raw := strings.TrimSpace(os.Getenv("COLUMNS")); raw != "" {
		if cols, err := strconv.Atoi(raw); err == nil && cols > 0 {
			return cols
		}
	}
	return 0
}
