// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"bytes"
	"os/exec"
	"strings"
	"sync"

	"github.com/terramate-io/terramate/errors"
)

// cmdCache runs the commands of run_cmd and keeps their results.
type cmdCache struct {
	mu      sync.Mutex
	entries map[string]*cmdEntry
}

// cmdEntry is the result of a command.
type cmdEntry struct {
	once sync.Once
	out  string
	err  error
}

// run runs the command in the directory dir and returns its standard
// output, without the last line break. Nothing is printed. The result is
// kept per directory, or for all directories if globalCache is set.
func (c *cmdCache) run(dir string, command []string, noCache, globalCache bool) (string, error) {
	if noCache {
		return runCommand(dir, command)
	}
	key := cmdKey(dir, command, globalCache)

	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]*cmdEntry{}
	}
	entry, ok := c.entries[key]
	if !ok {
		entry = &cmdEntry{}
		c.entries[key] = entry
	}
	c.mu.Unlock()

	entry.once.Do(func() {
		entry.out, entry.err = runCommand(dir, command)
	})
	return entry.out, entry.err
}

// cmdKey returns the key that the result of a command is kept by.
func cmdKey(dir string, command []string, globalCache bool) string {
	key := strings.Join(command, "\x00")
	if !globalCache {
		key = dir + "\x00" + key
	}
	return key
}

func runCommand(dir string, command []string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = dir
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", errors.E(err, "running %q: %s", strings.Join(command, " "), strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSuffix(stdout.String(), "\n"), nil
}
