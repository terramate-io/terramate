// Copyright 2026 Terramate GmbH
// SPDX-License-Identifier: MPL-2.0

package extract

import (
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	getter "github.com/hashicorp/go-getter"
	"github.com/terramate-io/hcl/v2"
	"github.com/terramate-io/terramate/errors"
)

// The environment variables that redirect the source of a module, as the
// --source and --source-map flags of Terragrunt do. Terragrunt also reads
// the deprecated names. A variable that is empty is not set.
//
// TG_SOURCE replaces the source of the module as a whole, with its
// subdirectory, when Terragrunt runs the unit on its own. With run --all,
// Terragrunt appends the subdirectory of the unit to it, which is inside of
// it, so a change there is a change of TG_SOURCE either way. If both names
// are set, TG_SOURCE counts. It overrides the source map.
//
// TG_SOURCE_MAP is a list of URL=PATH pairs, separated by commas. If the URL
// of the source of the module, without its subdirectory and its query, is one
// of the URLs, PATH replaces it, and the subdirectory is kept. The entries of
// both names count; for a URL that both list, TERRAGRUNT_SOURCE_MAP counts.
// Terragrunt fails on an entry that is not a pair.
const (
	envSource              = "TG_SOURCE"
	envSourceDeprecated    = "TERRAGRUNT_SOURCE"
	envSourceMap           = "TG_SOURCE_MAP"
	envSourceMapDeprecated = "TERRAGRUNT_SOURCE_MAP"
)

// moduleNameRegexp takes the name of a module from the URL of its source,
// without the query, as Terragrunt does when it maps a source without a
// subdirectory: the name follows the last slash, up to the first dot. The
// name is the subdirectory of the path that the URL is mapped to.
var moduleNameRegexp = regexp.MustCompile(`(?:.+/)(.+?)(?:\.|$)`)

// redirectSource returns the source that Terragrunt downloads the module
// from, given the source of its configuration cfg, in the environment of the
// run. A local source that a variable sets is returned as an absolute path,
// so that a change of it changes the module. A relative path is relative to
// basedir, where Terragrunt runs.
//
// If Terragrunt fails on a variable, the source cannot be determined: it is
// recorded as undetermined, and the source of the configuration is returned.
func (r *run) redirectSource(source, basedir string, cfg *config) string {
	redirected := r.firstEnv(envSource, envSourceDeprecated)
	sourceMap, err := r.sourceMap()
	if err == nil && redirected != "" {
		return redirectedPath(basedir, redirected)
	}
	var (
		mapped   string
		isMapped bool
	)
	if err == nil {
		mapped, isMapped, err = mapSource(sourceMap, source)
	}
	switch {
	case err != nil:
		r.addUndetermined(cfg.sourceRange(), []string{"cannot determine the source of the module: " + err.Error()})
		return source
	case isMapped:
		return redirectedPath(basedir, mapped)
	}
	return source
}

// sourceFlag returns the source that TG_SOURCE or TERRAGRUNT_SOURCE set,
// for a module whose source cannot be determined. It replaces that source
// as a whole, or holds it with run --all, so the module is in it. It tells
// if one is set and Terragrunt takes it: a source map that Terragrunt fails
// on leaves the source unknown, as redirectSource does. The variables of
// the source map are looked up too, as for redirectSource.
func (r *run) sourceFlag() (string, bool) {
	redirected := r.firstEnv(envSource, envSourceDeprecated)
	_, err := r.sourceMap()
	return redirected, err == nil && redirected != ""
}

// firstEnv returns the value of the first of the environment variables that
// is not empty. All of them are looked up.
func (r *run) firstEnv(names ...string) string {
	var first string
	for _, name := range names {
		val, _ := r.lookupEnv(name)
		if first == "" {
			first = val
		}
	}
	return first
}

// sourceMap returns the URLs that TG_SOURCE_MAP and TERRAGRUNT_SOURCE_MAP
// map, and the paths that they map them to.
func (r *run) sourceMap() (map[string]string, error) {
	sourceMap := map[string]string{}
	var errs []string
	for _, name := range []string{envSourceMap, envSourceMapDeprecated} {
		val, _ := r.lookupEnv(name)
		for _, entry := range strings.Split(val, ",") {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			sourceURL, path, ok := strings.Cut(entry, "=")
			if !ok {
				errs = append(errs, name+" has the entry "+entry+", which is not of the form URL=PATH")
				continue
			}
			sourceMap[strings.TrimSpace(sourceURL)] = strings.TrimSpace(path)
		}
	}
	if len(errs) > 0 {
		return nil, errors.E("%s", strings.Join(errs, "; "))
	}
	return sourceMap, nil
}

// mapSource returns the source that the source map maps the source to, and
// if the map has the URL of the source.
func mapSource(sourceMap map[string]string, source string) (string, bool, error) {
	if len(sourceMap) == 0 {
		return "", false, nil
	}
	sourceURL, subdir := getter.SourceDirSubdir(source)
	switch {
	case sourceURL == "" && subdir == "":
		return "", false, errors.E("the source %q has no URL to map", source)
	case sourceURL == "":
		return "", false, nil
	}
	parsed, err := url.Parse(sourceURL)
	if err != nil {
		return "", false, errors.E("the URL of the source %q cannot be parsed: %v", source, err)
	}
	parsed.RawQuery = ""
	key := parsed.String()
	path, ok := sourceMap[key]
	if !ok {
		return "", false, nil
	}
	if path == "" {
		return "", false, errors.E("%s maps %s to an empty path", envSourceMap, key)
	}
	if subdir == "" {
		match := moduleNameRegexp.FindStringSubmatch(key)
		if len(match) != 2 {
			return "", false, errors.E("%s maps %s, whose module name cannot be determined", envSourceMap, key)
		}
		subdir = match[1]
	}
	// A path that is a URL with a query, like ?ref=, gets the subdirectory
	// in another way, but a remote source is not tracked anyway.
	return strings.TrimRight(path, `/\`) + "//" + strings.TrimLeft(subdir, `/\`), true, nil
}

// redirectedPath returns a source that a variable sets as an absolute path,
// if it is a local path. A relative path is relative to basedir. A source
// that is a URL, or that names a getter as in git::, is returned unchanged.
//
// Terragrunt takes a source as go-getter does: a source that no detector of
// a remote location takes, like github.com/, is a local path, whether or
// not it exists, also without a leading ./ and with backslashes on Windows.
func redirectedPath(basedir, source string) string {
	if strings.Contains(source, "::") || strings.Contains(source, "://") {
		return source
	}
	path := resolvePath(basedir, source)
	if isDir(path) || filepath.IsAbs(source) || isLocalSource(basedir, source) {
		return path
	}
	return source
}

// isLocalSource tells if go-getter takes the source as a local path, which
// is relative to basedir.
func isLocalSource(basedir, source string) bool {
	detected, err := getter.Detect(source, basedir, getter.Detectors)
	return err == nil && strings.HasPrefix(detected, "file://")
}

// sourceRange returns where the source of the module is set.
func (cfg *config) sourceRange() hcl.Range {
	for _, ref := range cfg.sources {
		_, isSet, err := ref.scope.needOptionalString(ref.attr, "terraform.source")
		if err != nil || isSet {
			return ref.attr.Expr.Range()
		}
	}
	return hcl.Range{}
}
