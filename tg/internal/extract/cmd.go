// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"bytes"
	"os"
	"os/exec"
	"sort"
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

// run runs the command in the directory dir, in the environment of the
// process changed by vars, and returns its standard output, without the last
// line break. Nothing is printed. The result is kept per directory, or for
// all directories if globalCache is set, and per environment: the Extractor
// is shared by loads in different environments, and a command that reads a
// variable gives a different result in each of them.
func (c *cmdCache) run(dir string, command []string, vars map[string]string, noCache, globalCache bool) (string, error) {
	overrides := sortedVars(vars)
	env := append(os.Environ(), overrides...)
	if noCache {
		return runCommand(dir, command, env)
	}
	key := strings.Join(overrides, "\x00") + "\x01" + cmdKey(dir, command, globalCache)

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
		entry.out, entry.err = runCommand(dir, command, env)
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

// sortedVars returns the variables as NAME=VALUE, sorted by name. Appended
// to the environment of the process, they replace its variables with the
// same names, since the last value of a variable is the one that counts.
func sortedVars(vars map[string]string) []string {
	names := make([]string, 0, len(vars))
	for name := range vars {
		names = append(names, name)
	}
	sort.Strings(names)
	env := make([]string, 0, len(names))
	for _, name := range names {
		env = append(env, name+"="+vars[name])
	}
	return env
}

func runCommand(dir string, command []string, env []string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", errors.E(err, "running %q: %s", strings.Join(command, " "), strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSuffix(stdout.String(), "\n"), nil
}
