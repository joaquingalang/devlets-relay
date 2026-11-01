// fakeclaude stands in for `claude` in tests.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

func main() {
	if rec := os.Getenv("FAKECLAUDE_RECORD"); rec != "" {
		wd, _ := os.Getwd()
		b, _ := json.Marshal(map[string]any{"args": os.Args[1:], "env": os.Environ(), "cwd": wd})
		_ = os.WriteFile(rec, b, 0o600)
	}
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		v := os.Getenv("FAKECLAUDE_VERSION")
		if v == "" {
			v = "2.1.316 (Claude Code)"
		}
		fmt.Println(v)
		return
	}
	f, err := os.Open(os.Getenv("FAKECLAUDE_FIXTURE"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer f.Close()
	sleep := os.Getenv("FAKECLAUDE_SLEEP") == "1"
	if c := os.Getenv("FAKECLAUDE_EXIT"); c != "" {
		code, _ := strconv.Atoi(c)
		defer func() { os.Exit(code) }()
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if sleep {
			if strings.Contains(line, `"type":"assistant"`) {
				fmt.Println(line)
				time.Sleep(5 * time.Second)
				return
			}
			continue
		}
		fmt.Println(line)
	}
}
