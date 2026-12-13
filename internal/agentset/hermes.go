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

// Hermes is a Python agent with one YAML config file. An OpenAI-compatible
// endpoint lives in "custom_providers" and the active model in "model", so
// Set edits those two blocks as text: the rest of the file (other
// providers, comments, key order) stays exactly as it was.

const (
	hermesProvider = "aswap"
	hermesAPIMode  = "chat_completions"
)

// hermesModelKeys are the "model" keys Set writes, and therefore the ones
// Unset has to put back. key_env/api_key_env are read as well: Hermes lets
// them outrank a literal api_key, so Set clears them.
var hermesModelKeys = []string{"provider", "base_url", "api_key", "api_mode", "default", "key_env", "api_key_env"}

func hermesConfigPath() string {
	return filepath.Join(config.HermesConfigDir(), "config.yaml")
}

// hermesBackupPath keeps the "model" values Set replaced, so Unset can put
// them back instead of leaving Hermes without a provider.
func hermesBackupPath() string {
	return filepath.Join(config.Home(), "hermes-model.json")
}

type hermesBackup struct {
	BaseURL string `json:"base_url"`
	// Keys maps a model key to the raw YAML value it had before Set, or
	// nil when the key did not exist.
	Keys map[string]*string `json:"keys"`
}

func setHermes(o Options) (Result, error) {
	path := hermesConfigPath()
	text, mode, err := readText(path)
	if err != nil {
		return Result{}, err
	}
	text, replaced, err := upsertListEntry(text, "custom_providers", hermesEntry(o), func(fields []string) bool {
		return hermesEntryIs(fields, o)
	})
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", path, err)
	}
	note := "provider aswap registered"
	if replaced {
		note = "provider aswap updated"
	}
	if !o.KeepDefault {
		prev, err := yamlValues(text, "model", hermesModelKeys)
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", path, err)
		}
		fields := []yamlField{
			{"provider", "custom"},
			{"base_url", quote(o.BaseURL + "/v1")},
			{"api_key", quote(o.Token)},
			{"api_mode", hermesAPIMode},
			{"default", quote(o.Model)},
		}
		text, err = setYAMLValues(text, "model", fields)
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", path, err)
		}
		text = deleteYAMLKeys(text, "model", "key_env", "api_key_env")
		if err := writeHermesBackup(o.BaseURL+"/v1", prev); err != nil {
			return Result{}, err
		}
		note += "; default model set to " + o.Model + ", previous settings saved in " + hermesBackupPath()
	}
	if err := writeFile(path, []byte(text), mode); err != nil {
		return Result{}, err
	}
	return Result{Agent: "hermes", Path: path, Note: note}, nil
}

func unsetHermes(o UnsetOptions) (Result, error) {
	path := hermesConfigPath()
	text, mode, err := readText(path)
	if err != nil {
		return Result{}, err
	}
	text, removed := removeListEntry(text, "custom_providers", func(fields []string) bool {
		return hermesEntryIs(fields, Options{BaseURL: o.BaseURL})
	})
	b := readHermesBackup()
	restored := false
	if b != nil && b.BaseURL != "" && yamlValueMatches(text, "model", "base_url", b.BaseURL) {
		text, err = restoreYAMLValues(text, "model", b.Keys)
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", path, err)
		}
		restored = true
	}
	// The backup described one Set; once the agent is cleaned up (or
	// someone else took the model over) it must not come back later.
	if b != nil {
		_ = os.Remove(hermesBackupPath())
	}
	switch {
	case removed && restored:
		return writeHermesResult(path, text, mode, "removed provider aswap and put the previous model settings back")
	case removed:
		return writeHermesResult(path, text, mode, "removed provider aswap; Hermes keeps the model it points at now, pick another with \"hermes model\"")
	case restored:
		return writeHermesResult(path, text, mode, "put the previous model settings back; no aswap provider was registered")
	}
	return Result{Agent: "hermes", Path: path, Note: "nothing to remove: " + path + " does not use aswap"}, nil
}

func writeHermesResult(path, text string, mode os.FileMode, note string) (Result, error) {
	if err := writeFile(path, []byte(text), mode); err != nil {
		return Result{}, err
	}
	return Result{Agent: "hermes", Path: path, Note: note}, nil
}

// hermesEntry is the custom_providers entry, with the fields Hermes' own
// "new endpoint" flow stores (name, base_url, api_key, model, api_mode).
func hermesEntry(o Options) []yamlField {
	return []yamlField{
		{"name", hermesProvider},
		{"base_url", quote(o.BaseURL + "/v1")},
		{"api_key", quote(o.Token)},
		{"model", quote(o.Model)},
		{"api_mode", hermesAPIMode},
	}
}

// hermesEntryIs reports whether one custom_providers entry is aswap's: by
// name, or by pointing at the same proxy address.
func hermesEntryIs(fields []string, o Options) bool {
	if raw, _, ok := fieldValue(fields, "name"); ok && unquote(raw) == hermesProvider {
		return true
	}
	raw, _, ok := fieldValue(fields, "base_url")
	if !ok {
		return false
	}
	return sameURL(unquote(raw), o.BaseURL+"/v1")
}

func sameURL(a, b string) bool {
	return strings.TrimSuffix(a, "/") == strings.TrimSuffix(b, "/")
}

func readText(path string) (string, os.FileMode, error) {
	mode := os.FileMode(0o600)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", mode, nil
	}
	if err != nil {
		return "", mode, err
	}
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	return string(b), mode, nil
}

func writeHermesBackup(baseURL string, keys map[string]*string) error {
	if readHermesBackup() != nil {
		// What the file looked like before the first Set: a second Set
		// must not save aswap's own values as the thing to restore.
		return nil
	}
	b, err := json.MarshalIndent(hermesBackup{BaseURL: baseURL, Keys: keys}, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(hermesBackupPath(), append(b, '\n'), 0o600)
}

func readHermesBackup() *hermesBackup {
	b, err := os.ReadFile(hermesBackupPath())
	if err != nil {
		return nil
	}
	var out hermesBackup
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return &out
}

// yamlField is one "key: value" pair, value already quoted when needed.
type yamlField struct {
	Key   string
	Value string
}

// yamlKeyLine splits a "key: value" line. Blank lines, comments and list
// items are not keys.
func yamlKeyLine(line string) (indent int, key, value string, ok bool) {
	indent = len(line) - len(strings.TrimLeft(line, " "))
	if indent == len(line) {
		return 0, "", "", false
	}
	rest := line[indent:]
	if rest == "" || strings.HasPrefix(rest, "#") || rest == "-" {
		return 0, "", "", false
	}
	i := strings.Index(rest, ":")
	if i <= 0 {
		return 0, "", "", false
	}
	key = strings.TrimSpace(rest[:i])
	if key == "" || strings.ContainsAny(key, " \t") {
		return 0, "", "", false
	}
	return indent, key, strings.TrimSpace(rest[i+1:]), true
}

// isListItem reports a YAML sequence item, which may sit at the same
// indentation as its key or one level deeper.
func isListItem(line string) bool {
	t := strings.TrimLeft(line, " ")
	return strings.HasPrefix(t, "- ") || t == "-"
}

// blockRange is a top-level key and its value: from its line up to the next
// top-level key. Its value may be a colon-less list at column 0, so list
// items do not end the block.
func blockRange(lines []string, key string) (start, end int, ok bool) {
	for i, line := range lines {
		ind, k, _, isKey := yamlKeyLine(line)
		if !isKey || ind != 0 || k != key {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			if strings.HasPrefix(lines[j], " ") || strings.HasPrefix(lines[j], "\t") || isListItem(lines[j]) {
				continue
			}
			return i, j, true
		}
		return i, len(lines), true
	}
	return 0, 0, false
}

// inlineValue is what follows a top-level "key:" on its own line.
func inlineValue(lines []string, start int) string {
	_, _, v, _ := yamlKeyLine(lines[start])
	return v
}

// childIndent is the indentation of the block's first keyed line, so new
// keys match the file instead of guessing.
func childIndent(lines []string, start, end int) string {
	for _, line := range lines[start+1 : end] {
		if ind, _, _, ok := yamlKeyLine(line); ok && ind > 0 {
			return strings.Repeat(" ", ind)
		}
	}
	return "  "
}

// insertBeforeBlankEnd puts new lines at the end of a block, above the blank
// lines that separate it from the next key.
func insertBeforeBlankEnd(lines []string, start, end int, add []string) []string {
	at := end
	for at > start+1 && strings.TrimSpace(lines[at-1]) == "" {
		at--
	}
	out := make([]string, 0, len(lines)+len(add))
	out = append(out, lines[:at]...)
	out = append(out, add...)
	out = append(out, lines[at:]...)
	return out
}

// fieldValue finds a key inside an entry's lines.
func fieldValue(lines []string, key string) (raw string, indent int, ok bool) {
	for _, line := range lines {
		if ind, k, v, ok := yamlKeyLine(line); ok && k == key {
			return v, ind, true
		}
	}
	return "", 0, false
}

// listItems returns the [start, end) range of every item in a sequence
// block, so callers can inspect or replace one entry at a time.
func listItems(lines []string, start, end int) [][2]int {
	var out [][2]int
	for i := start + 1; i < end; i++ {
		if !isListItem(lines[i]) {
			continue
		}
		j := i + 1
		for j < end && !isListItem(lines[j]) {
			j++
		}
		out = append(out, [2]int{i, j})
		i = j - 1
	}
	return out
}

// dashIndent is the indentation of a block's list items, or "  " when the
// block is new or empty.
func dashIndent(lines []string, start, end int) string {
	if items := listItems(lines, start, end); len(items) > 0 {
		line := lines[items[0][0]]
		return line[:len(line)-len(strings.TrimLeft(line, " "))]
	}
	return "  "
}

// upsertListEntry adds fields to a top-level sequence, replacing the item
// isOurs accepts. Every other item and the rest of the file stay as they are.
func upsertListEntry(text, key string, fields []yamlField, isOurs func([]string) bool) (string, bool, error) {
	lines := strings.Split(text, "\n")
	start, end, ok := blockRange(lines, key)
	if !ok {
		out := trimTrailingBlank(lines)
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, key+":")
		out = append(out, renderYAMLFields(fields, "  ", true)...)
		return strings.Join(out, "\n") + "\n", false, nil
	}
	switch v := inlineValue(lines, start); v {
	case "":
	case "[]":
		lines[start] = key + ":"
	default:
		return "", false, fmt.Errorf("%s is %q, not a YAML list; fix it by hand first", key, v)
	}
	dash := dashIndent(lines, start, end)
	for _, item := range listItems(lines, start, end) {
		if !isOurs(lines[item[0]:item[1]]) {
			continue
		}
		out := make([]string, 0, len(lines))
		out = append(out, lines[:item[0]]...)
		out = append(out, renderYAMLFields(fields, dash, true)...)
		out = append(out, lines[item[1]:]...)
		return strings.Join(out, "\n"), true, nil
	}
	out := insertBeforeBlankEnd(lines, start, end, renderYAMLFields(fields, dash, true))
	return strings.Join(out, "\n"), false, nil
}

// removeListEntry drops the item isOurs accepts, and the key itself when
// the sequence ends up empty.
func removeListEntry(text, key string, isOurs func([]string) bool) (string, bool) {
	lines := strings.Split(text, "\n")
	start, end, ok := blockRange(lines, key)
	if !ok || inlineValue(lines, start) == "[]" {
		return text, false
	}
	itemStart, itemEnd := -1, -1
	for _, item := range listItems(lines, start, end) {
		if isOurs(lines[item[0]:item[1]]) {
			itemStart, itemEnd = item[0], item[1]
			break
		}
	}
	if itemStart < 0 {
		return text, false
	}
	out := append([]string{}, lines[:itemStart]...)
	out = append(out, lines[itemEnd:]...)
	// An empty "custom_providers:" is the same as none to Hermes, and a
	// bare key looks unfinished, so drop it with its blanks.
	s, e, ok := blockRange(out, key)
	if ok && len(listItems(out, s, e)) == 0 {
		out = append(out[:s], out[e:]...)
	}
	return strings.Join(out, "\n"), true
}

func trimTrailingBlank(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// renderYAMLFields renders fields as a sequence item ("  - key: value" then
// "    key: value"; Hermes writes its dashes at either column 0 or 2), or as
// mapping keys one level in when item is false.
func renderYAMLFields(fields []yamlField, dash string, item bool) []string {
	out := make([]string, 0, len(fields))
	for i, f := range fields {
		switch {
		case item && i == 0:
			out = append(out, dash+"- "+f.Key+": "+f.Value)
		case item:
			out = append(out, dash+"  "+f.Key+": "+f.Value)
		default:
			out = append(out, "  "+f.Key+": "+f.Value)
		}
	}
	return out
}

// yamlValues reads the raw values of keys in a top-level block; a missing
// key maps to nil.
func yamlValues(text, key string, keys []string) (map[string]*string, error) {
	lines := strings.Split(text, "\n")
	out := map[string]*string{}
	start, end, ok := blockRange(lines, key)
	if !ok {
		for _, k := range keys {
			out[k] = nil
		}
		return out, nil
	}
	if v := inlineValue(lines, start); v != "" && v != "{}" {
		return nil, fmt.Errorf("%s is %q, not a mapping", key, v)
	}
	for _, k := range keys {
		if raw, _, ok := fieldValue(lines[start+1:end], k); ok {
			v := raw
			out[k] = &v
			continue
		}
		out[k] = nil
	}
	return out, nil
}

// setYAMLValues sets keys inside a top-level block, creating the block when
// it is missing and matching the indentation it already uses.
func setYAMLValues(text, key string, fields []yamlField) (string, error) {
	lines := strings.Split(text, "\n")
	start, end, ok := blockRange(lines, key)
	if !ok {
		out := trimTrailingBlank(lines)
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, key+":")
		out = append(out, renderYAMLFields(fields, "", false)...)
		return strings.Join(out, "\n") + "\n", nil
	}
	if v := inlineValue(lines, start); v != "" {
		if v != "{}" {
			return "", fmt.Errorf("%s is %q, not a mapping", key, v)
		}
		// An inline empty mapping gives child keys nowhere to go.
		lines[start] = key + ":"
	}
	indent := childIndent(lines, start, end)
	for _, f := range fields {
		at := -1
		for i := start + 1; i < end; i++ {
			if ind, k, _, ok := yamlKeyLine(lines[i]); ok && k == f.Key && ind > 0 {
				at = i
				break
			}
		}
		if at >= 0 {
			lines[at] = indent + f.Key + ": " + f.Value
			continue
		}
		lines = insertBeforeBlankEnd(lines, start, end, []string{indent + f.Key + ": " + f.Value})
		_, end, _ = blockRange(lines, key)
	}
	return strings.Join(lines, "\n"), nil
}

// deleteYAMLKeys drops keys from a top-level block. Set uses it for the
// environment-variable pointers that would outrank the token it writes.
func deleteYAMLKeys(text, key string, names ...string) string {
	lines := strings.Split(text, "\n")
	start, end, ok := blockRange(lines, key)
	if !ok {
		return text
	}
	drop := map[string]bool{}
	for _, n := range names {
		drop[n] = true
	}
	out := append([]string{}, lines[:start+1]...)
	for _, line := range lines[start+1 : end] {
		if ind, k, _, isKey := yamlKeyLine(line); isKey && ind > 0 && drop[k] {
			continue
		}
		out = append(out, line)
	}
	out = append(out, lines[end:]...)
	return strings.Join(out, "\n")
}

// restoreYAMLValues puts raw values back; nil removes a key. A block that
// ends up with no keys is removed whole, as it was before Set.
func restoreYAMLValues(text, key string, values map[string]*string) (string, error) {
	lines := strings.Split(text, "\n")
	start, end, ok := blockRange(lines, key)
	if !ok {
		return text, nil
	}
	if v := inlineValue(lines, start); v != "" && v != "{}" {
		return "", fmt.Errorf("%s is %q, not a mapping", key, v)
	}
	indent := childIndent(lines, start, end)
	for i := end - 1; i > start; i-- {
		ind, k, _, ok := yamlKeyLine(lines[i])
		if !ok || ind == 0 {
			continue
		}
		raw, want := values[k]
		if !want {
			continue
		}
		if raw == nil {
			lines = append(lines[:i], lines[i+1:]...)
			end--
			continue
		}
		lines[i] = indent + k + ": " + *raw
	}
	// A key Set dropped (an api_key_env it had to outrank) goes back at the
	// end of the block; a block left with nothing is removed, as it was
	// before Set.
	_, end, _ = blockRange(lines, key)
	for _, k := range hermesModelKeys {
		raw := values[k]
		if raw == nil {
			continue
		}
		if _, _, found := fieldValue(lines[start+1:end], k); found {
			continue
		}
		lines = insertBeforeBlankEnd(lines, start, end, []string{indent + k + ": " + *raw})
		_, end, _ = blockRange(lines, key)
	}
	_, end, _ = blockRange(lines, key)
	for _, line := range lines[start+1 : end] {
		if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "#") {
			return strings.Join(lines, "\n"), nil
		}
	}
	out := append([]string{}, lines[:start]...)
	out = append(out, lines[end:]...)
	return strings.Join(out, "\n"), nil
}

// yamlValueMatches reports whether a key inside a block holds want.
func yamlValueMatches(text, key, field, want string) bool {
	lines := strings.Split(text, "\n")
	start, end, ok := blockRange(lines, key)
	if !ok {
		return false
	}
	raw, _, ok := fieldValue(lines[start+1:end], field)
	if !ok {
		return false
	}
	return sameURL(unquote(raw), want)
}

// unquote strips the quoting a YAML string may carry. Values aswap writes
// are always double quoted; single quotes are YAML's other style.
func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
		s = strings.ReplaceAll(s, `\"`, `"`)
		return strings.ReplaceAll(s, `\\`, `\`)
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	return s
}
