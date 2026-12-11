// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
		return runCommand(dir, command, vars, env)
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
		entry.out, entry.err = runCommand(dir, command, vars, env)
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

func runCommand(dir string, command []string, vars map[string]string, env []string) (string, error) {
	name, err := commandPath(command[0], vars, runtime.GOOS == "windows")
	if err != nil {
		return "", errors.E(err, "running %q", strings.Join(command, " "))
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(name, command[1:]...)
	cmd.Args[0] = command[0]
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", errors.E(err, "running %q: %s", strings.Join(command, " "), strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSuffix(stdout.String(), "\n"), nil
}

// commandPath returns the program that Terragrunt runs for the command
// name. Terragrunt looks a name without a directory up in its own PATH,
// which is the PATH of the environment that it runs in, while exec.Command
// looks it up in the PATH of this process. So the name is looked up here in
// the PATH of vars, with the extensions of PATHEXT on Windows. A name with a
// directory, or a name when vars set no PATH, is returned as it is, and
// exec.Command finds it as Terragrunt does.
func commandPath(name string, vars map[string]string, windows bool) (string, error) {
	if filepath.Base(name) != name {
		return name, nil
	}
	path, ok := lookupVar(vars, "PATH", windows)
	if !ok {
		return name, nil
	}
	var exts []string
	if windows {
		pathext, ok := lookupVar(vars, "PATHEXT", true)
		if !ok {
			pathext = os.Getenv("PATHEXT")
		}
		exts = pathExts(pathext)
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			if windows {
				// Go skips the empty entries on Windows.
				continue
			}
			dir = "."
		}
		file, ok := findProgram(filepath.Join(dir, name), exts, windows)
		if !ok {
			continue
		}
		if !filepath.IsAbs(file) {
			// Go does not run a program that it finds in a relative
			// directory of PATH.
			return "", &exec.Error{Name: name, Err: exec.ErrDot}
		}
		return file, nil
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

// findProgram returns the program at path, as exec.LookPath finds it in a
// directory of PATH. On Windows, it is a file that path names, or path with
// one of the extensions exts, in that order. Elsewhere, it is the file that
// path names if it may be executed.
func findProgram(path string, exts []string, windows bool) (string, bool) {
	isFile := func(path string) (os.FileInfo, bool) {
		info, err := os.Stat(path)
		return info, err == nil && !info.IsDir()
	}
	if !windows {
		info, ok := isFile(path)
		return path, ok && info.Mode()&0o111 != 0
	}
	if strings.LastIndex(path, ".") > strings.LastIndexAny(path, `:\/`) {
		if _, ok := isFile(path); ok {
			return path, true
		}
	}
	for _, ext := range exts {
		if _, ok := isFile(path + ext); ok {
			return path + ext, true
		}
	}
	return "", false
}

// pathExts returns the extensions of programs that the value of PATHEXT
// lists, as exec.LookPath takes them on Windows.
func pathExts(pathext string) []string {
	if pathext == "" {
		return []string{".com", ".exe", ".bat", ".cmd"}
	}
	var exts []string
	for _, ext := range strings.Split(strings.ToLower(pathext), ";") {
		if ext == "" {
			continue
		}
		if ext[0] != '.' {
			ext = "." + ext
		}
		exts = append(exts, ext)
	}
	return exts
}
