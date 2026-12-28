package agentset

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jauharibill/aswap/internal/config"
)

// Helix (hx) is a Rust coding agent with one config.toml. A custom endpoint
// lives in a [[custom_providers]] entry and the active model in [model], so
// Set edits those two blocks as text: the rest of the file (other entries,
// comments, key order) stays exactly as it was.

const (
	hxProvider      = "aswap"
	hxDialect       = "openai_compat"
	hxProvidersKey  = "custom_providers"
	hxModelTable    = "model"
	hxDefaultConfig = "config.toml"
)

// hxModelKeys are the [model] keys Set writes, and therefore the ones Unset
// has to put back. base_url, api_key and api_key_env are cleared too: a
// custom provider takes its URL and key from its own entry, and these
// outrank it when they are set.
var hxModelKeys = []string{"provider", "model", "base_url", "api_key", "api_key_env"}

func hxConfigPath() string {
	return filepath.Join(config.HxConfigDir(), hxDefaultConfig)
}

// hxBackupPath keeps the [model] values Set replaced, so Unset can put them
// back instead of leaving Helix without a model.
func hxBackupPath() string {
	return filepath.Join(config.Home(), "hx-model.json")
}

type hxBackup struct {
	BaseURL string `json:"base_url"`
	// Keys maps a [model] key to the raw TOML value it had before Set, or
	// nil when the key did not exist.
	Keys map[string]*string `json:"keys"`
}

func setHx(o Options) (Result, error) {
	path := hxConfigPath()
	text, mode, err := readText(path)
	if err != nil {
		return Result{}, err
	}
	text, replaced, err := upsertHxEntry(text, hxEntry(o), func(body []string) bool {
		return hxEntryIs(body, o)
	})
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", path, err)
	}
	note := "provider aswap registered"
	if replaced {
		note = "provider aswap updated"
	}
	if !o.KeepDefault {
		prev, err := tomlTableValues(text, hxModelTable, hxModelKeys)
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", path, err)
		}
		text, err = setTomlTable(text, hxModelTable, []tomlField{
			{"provider", quote(hxProvider)},
			{"model", quote(o.Model)},
			{"base_url", `""`},
			{"api_key", `""`},
		})
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", path, err)
		}
		text = deleteTomlKeys(text, hxModelTable, "api_key_env")
		if err := writeHxBackup(o.BaseURL+"/v1", prev); err != nil {
			return Result{}, err
		}
		note += "; default model set to " + o.Model + ", previous settings saved in " + hxBackupPath()
	}
	if err := writeHxConfig(path, text, mode); err != nil {
		return Result{}, err
	}
	return Result{Agent: "hx", Path: path, Note: note}, nil
}

func unsetHx(o UnsetOptions) (Result, error) {
	path := hxConfigPath()
	text, mode, err := readText(path)
	if err != nil {
		return Result{}, err
	}
	text, removed := removeHxEntry(text, func(body []string) bool {
		return hxEntryIs(body, Options{BaseURL: o.BaseURL})
	})
	b := readHxBackup()
	restored := false
	if b != nil && b.BaseURL != "" && hxModelIsAswap(text) {
		text, err = restoreTomlTable(text, hxModelTable, b.Keys, hxModelKeys)
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", path, err)
		}
		restored = true
	}
	// The backup described one Set; once the agent is cleaned up (or
	// someone else took the model over) it must not come back later.
	if b != nil {
		_ = os.Remove(hxBackupPath())
	}
	switch {
	case removed && restored:
		return writeHxResult(path, text, mode, "removed provider aswap and put the previous model settings back")
	case removed:
		return writeHxResult(path, text, mode, "removed provider aswap; Helix keeps the model it points at now, pick another with \"/model\"")
	case restored:
		return writeHxResult(path, text, mode, "put the previous model settings back; no aswap provider was registered")
	}
	return Result{Agent: "hx", Path: path, Note: "nothing to remove: " + path + " does not use aswap"}, nil
}

func writeHxResult(path, text string, mode os.FileMode, note string) (Result, error) {
	if strings.TrimSpace(text) == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Result{}, err
		}
		return Result{
			Agent: "hx",
			Path:  path,
			Note:  note + "; removed " + path + " (it held nothing but the aswap provider)",
		}, nil
	}
	if err := writeHxConfig(path, text, mode); err != nil {
		return Result{}, err
	}
	return Result{Agent: "hx", Path: path, Note: note}, nil
}

func writeHxConfig(path, text string, mode os.FileMode) error {
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return writeFile(path, []byte(text), mode)
}

// hxEntry is the [[custom_providers]] entry: the name Helix puts in
// [model].provider, the dialect and URL of the proxy, its token, and the
// model to show in the picker.
func hxEntry(o Options) []string {
	return []string{
		"name = " + quote(hxProvider),
		"dialect = " + quote(hxDialect),
		"base_url = " + quote(o.BaseURL+"/v1"),
		"api_key = " + quote(o.Token),
		"models = [" + quote(o.Model) + "]",
	}
}

// hxEntryIs reports whether one [[custom_providers]] entry is aswap's: by
// name, or by pointing at the same proxy address.
func hxEntryIs(body []string, o Options) bool {
	if raw, ok := tomlValue(body, "name"); ok && unquote(raw) == hxProvider {
		return true
	}
	raw, ok := tomlValue(body, "base_url")
	if !ok {
		return false
	}
	return sameURL(unquote(raw), o.BaseURL+"/v1")
}

// hxModelIsAswap reports whether [model] still points at aswap, the only
// case where the values Set replaced are aswap's to restore.
func hxModelIsAswap(text string) bool {
	lines := strings.Split(text, "\n")
	t, ok, err := findTomlTable(lines, hxModelTable)
	if !ok || err != nil {
		return false
	}
	raw, ok := tomlValue(lines[t.start+1:t.end], "provider")
	return ok && unquote(raw) == hxProvider
}

func writeHxBackup(baseURL string, keys map[string]*string) error {
	if readHxBackup() != nil {
		// What the file looked like before the first Set: a second Set
		// must not save aswap's own values as the thing to restore.
		return nil
	}
	b, err := json.MarshalIndent(hxBackup{BaseURL: baseURL, Keys: keys}, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(hxBackupPath(), append(b, '\n'), 0o600)
}

func readHxBackup() *hxBackup {
	b, err := os.ReadFile(hxBackupPath())
	if err != nil {
		return nil
	}
	var out hxBackup
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return &out
}

// tomlField is one "key = value" line, value already rendered.
type tomlField struct {
	Key   string
	Value string
}

// tomlTable is one table in a TOML document: its header line and the lines
// that follow it up to the next header.
type tomlTable struct {
	name  string
	array bool
	start int
	end   int
}

// findTomlTables lists every table header in order, so an edit can rewrite
// one block's keys and leave every other line untouched. A header is a line
// that holds nothing but "[name]" or "[[name]]", with a comment after it
// allowed, the way Helix writes config.toml.
func findTomlTables(lines []string) []tomlTable {
	var out []tomlTable
	for i, line := range lines {
		name, array, ok := parseTomlHeader(strings.TrimSpace(line))
		if !ok {
			continue
		}
		if len(out) > 0 {
			out[len(out)-1].end = i
		}
		out = append(out, tomlTable{name: name, array: array, start: i, end: len(lines)})
	}
	return out
}

// parseTomlHeader reads the name of a "[name]" or "[[name]]" line.
func parseTomlHeader(trimmed string) (name string, array bool, ok bool) {
	if !strings.HasPrefix(trimmed, "[") {
		return "", false, false
	}
	// TOML allows a comment after a header, and Helix keeps the comments it
	// was given, so "[model] # active" is still the [model] table.
	if i := strings.Index(trimmed, "]"); i >= 0 {
		if tail := strings.TrimSpace(trimmed[i+1:]); tail == "" || strings.HasPrefix(tail, "#") {
			trimmed = trimmed[:i+1]
		}
	}
	array = strings.HasPrefix(trimmed, "[[")
	name = strings.TrimSpace(strings.Trim(trimmed, "[]"))
	return name, array, name != "" && !strings.ContainsAny(name, "[]")
}

// findTomlTable finds a [name] block; a [[name]] list is the wrong shape.
func findTomlTable(lines []string, name string) (tomlTable, bool, error) {
	for _, t := range findTomlTables(lines) {
		if t.name != name {
			continue
		}
		if t.array {
			return tomlTable{}, false, fmt.Errorf("%s is a [[list of tables]], not a [table]; fix it by hand first", name)
		}
		return t, true, nil
	}
	return tomlTable{}, false, nil
}

// tomlValue reads a key's raw value from the lines inside one table.
func tomlValue(lines []string, key string) (string, bool) {
	for _, line := range lines {
		if k, v, ok := splitKey(line); ok && k == key {
			return v, true
		}
	}
	return "", false
}

// tomlTableValues reads the raw values of keys inside a [table]; a missing
// key, or a missing table, maps to nil.
func tomlTableValues(text, table string, keys []string) (map[string]*string, error) {
	out := map[string]*string{}
	for _, k := range keys {
		out[k] = nil
	}
	lines := strings.Split(text, "\n")
	t, ok, err := findTomlTable(lines, table)
	if !ok || err != nil {
		return out, err
	}
	for _, k := range keys {
		if raw, found := tomlValue(lines[t.start+1:t.end], k); found {
			v := raw
			out[k] = &v
		}
	}
	return out, nil
}

// setTomlTable sets keys inside a [table], in place, adding the table at the
// end of the file when Helix has none yet.
func setTomlTable(text, table string, fields []tomlField) (string, error) {
	lines := strings.Split(text, "\n")
	t, ok, err := findTomlTable(lines, table)
	if err != nil {
		return "", err
	}
	if !ok {
		out := trimTrailingBlank(lines)
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, "["+table+"]")
		for _, f := range fields {
			out = append(out, f.Key+" = "+f.Value)
		}
		return strings.Join(out, "\n"), nil
	}
	for _, f := range fields {
		at := -1
		for i := t.start + 1; i < t.end; i++ {
			if k, _, ok := splitKey(lines[i]); ok && k == f.Key {
				at = i
				break
			}
		}
		if at >= 0 {
			lines[at] = f.Key + " = " + f.Value
			continue
		}
		lines = insertBeforeBlankEnd(lines, t.start, t.end, []string{f.Key + " = " + f.Value})
		t, _, err = findTomlTable(lines, table)
		if err != nil {
			return "", err
		}
	}
	return strings.Join(lines, "\n"), nil
}

// deleteTomlKeys drops keys from a [table]. Set uses it for the pointers
// that would outrank the token it writes.
func deleteTomlKeys(text, table string, names ...string) string {
	lines := strings.Split(text, "\n")
	t, ok, err := findTomlTable(lines, table)
	if !ok || err != nil {
		return text
	}
	drop := map[string]bool{}
	for _, n := range names {
		drop[n] = true
	}
	out := append([]string{}, lines[:t.start+1]...)
	for _, line := range lines[t.start+1 : t.end] {
		if k, _, ok := splitKey(line); ok && drop[k] {
			continue
		}
		out = append(out, line)
	}
	out = append(out, lines[t.end:]...)
	return strings.Join(out, "\n")
}

// upsertHxEntry rewrites the [[custom_providers]] entry isOurs accepts, or
// appends one at the end of the file.
func upsertHxEntry(text string, entry []string, isOurs func([]string) bool) (string, bool, error) {
	if _, ok := topLevelValue(text, hxProvidersKey); ok {
		return "", false, fmt.Errorf("%s is a plain key, not a [[list of tables]]; fix it by hand first", hxProvidersKey)
	}
	lines := strings.Split(text, "\n")
	for _, t := range findTomlTables(lines) {
		if t.name != hxProvidersKey {
			continue
		}
		if !t.array {
			return "", false, fmt.Errorf("%s is a [table], not a [[list of tables]]; fix it by hand first", hxProvidersKey)
		}
		if !isOurs(lines[t.start+1 : t.end]) {
			continue
		}
		// The blank lines that closed the old entry stay, so the next table
		// keeps the same distance it had.
		bodyEnd := t.end
		for bodyEnd > t.start+1 && strings.TrimSpace(lines[bodyEnd-1]) == "" {
			bodyEnd--
		}
		out := append([]string{}, lines[:t.start+1]...)
		out = append(out, entry...)
		out = append(out, lines[bodyEnd:]...)
		return strings.Join(out, "\n"), true, nil
	}
	out := trimTrailingBlank(lines)
	if len(out) > 0 {
		out = append(out, "")
	}
	out = append(out, "[["+hxProvidersKey+"]]")
	out = append(out, entry...)
	return strings.Join(out, "\n") + "\n", false, nil
}

// removeHxEntry drops the [[custom_providers]] entry isOurs accepts, with
// the blank lines that set it apart from its neighbours.
func removeHxEntry(text string, isOurs func([]string) bool) (string, bool) {
	lines := strings.Split(text, "\n")
	for _, t := range findTomlTables(lines) {
		if t.name != hxProvidersKey || !t.array {
			continue
		}
		if !isOurs(lines[t.start+1 : t.end]) {
			continue
		}
		return strings.Join(cutTomlTable(lines, t), "\n"), true
	}
	return text, false
}

// restoreTomlTable puts raw values back into a [table]: a nil value removes
// the key Set added, a key Set dropped goes back at the end, and a table
// left with no keys is cut whole, as it was before Set.
func restoreTomlTable(text, table string, values map[string]*string, order []string) (string, error) {
	lines := strings.Split(text, "\n")
	t, ok, err := findTomlTable(lines, table)
	if !ok || err != nil {
		return text, err
	}
	for i := t.end - 1; i > t.start; i-- {
		k, _, isKey := splitKey(lines[i])
		if !isKey {
			continue
		}
		raw, want := values[k]
		if !want {
			continue
		}
		if raw == nil {
			lines = append(lines[:i], lines[i+1:]...)
			t.end--
			continue
		}
		lines[i] = k + " = " + *raw
	}
	for _, k := range order {
		raw := values[k]
		if raw == nil {
			continue
		}
		t, ok, err = findTomlTable(lines, table)
		if !ok || err != nil {
			return strings.Join(lines, "\n"), err
		}
		if _, found := tomlValue(lines[t.start+1:t.end], k); found {
			continue
		}
		lines = insertBeforeBlankEnd(lines, t.start, t.end, []string{k + " = " + *raw})
	}
	t, ok, err = findTomlTable(lines, table)
	if !ok || err != nil {
		return strings.Join(lines, "\n"), err
	}
	for _, line := range lines[t.start+1 : t.end] {
		if _, _, isKey := splitKey(line); isKey {
			return strings.Join(lines, "\n"), nil
		}
	}
	return strings.Join(cutTomlTable(lines, t), "\n"), nil
}

// cutTomlTable removes a table's lines, its header and the blanks above it
// included.
func cutTomlTable(lines []string, t tomlTable) []string {
	start := t.start
	for start > 0 && strings.TrimSpace(lines[start-1]) == "" {
		start--
	}
	out := append([]string{}, lines[:start]...)
	return append(out, lines[t.end:]...)
}
