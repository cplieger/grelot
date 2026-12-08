package cli

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cplieger/grelot/v2/internal/provider"
	"github.com/cplieger/grelot/v2/internal/statefile"
)

// lineHookFile asks the agent to install an older hook file again: grelot
// never rewrites one itself.
const lineHookFile = "grelot: this host's grelot hook file is version %d and this client needs version %d; install the hook file again as docs/hosts/%s.md in the grelot repository says"

// markHookFile is the hook-file notice printed for a provider, keyed by
// the provider and both versions, so a client needing a newer version
// prints it again.
const markHookFile = "hookfile"

// hookFileDir holds, per provider, the hook-file version its last hook run
// passed, for grelot update. A provider name is a safe file name.
func hookFileDir(configDir string) string {
	return filepath.Join(configDir, "grelot", "state", "hookfiles")
}

// recordHookFile keeps the hook file's version for grelot update, writing
// only when it changed.
func (h *hookCall) recordHookFile() {
	file := filepath.Join(hookFileDir(h.ConfigDir), h.prov.Name)
	if v, ok := readHookFile(file); ok && v == h.hooks {
		return
	}
	_ = statefile.Replace(file, []byte(strconv.Itoa(h.hooks)+"\n"))
}

func readHookFile(file string) (int, bool) {
	data, err := statefile.Read(file, 32)
	if err != nil || data == nil {
		return 0, false
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(data)))
	return v, err == nil && v >= 0
}

// withHookFileNotice puts the hook-file notice before text the first time
// a start of this provider runs an older hook file. The mark is touched on
// later starts so markLife never prunes it while the old file stays.
func (h *hookCall) withHookFileNotice(text string) string {
	need := h.prov.Hooks.Version
	if h.hooks >= need || h.unconfigured {
		return text
	}
	key := fmt.Sprintf("%s\x00%d\x00%d", h.prov.Name, h.hooks, need)
	if h.marks.Has(markHookFile, key) {
		h.marks.Touch(markHookFile, key, hookedRefresh)
		return text
	}
	if h.oneShot() {
		return text
	}
	h.onPrint(markHookFile, key)
	line := fmt.Sprintf(lineHookFile, h.hooks, need, h.prov.Name)
	if text == "" {
		return line + "\n"
	}
	return line + "\n" + text
}

// hookFileLines are the hook-file notices of every provider in set whose
// last hook run passed a version older than the one it needs.
func hookFileLines(configDir string, set *provider.Set) []string {
	var lines []string
	for _, name := range set.Names() {
		p, err := set.Get(name)
		if err != nil {
			continue
		}
		v, ok := readHookFile(filepath.Join(hookFileDir(configDir), name))
		if ok && v < p.Hooks.Version {
			lines = append(lines, fmt.Sprintf(lineHookFile, v, p.Hooks.Version, name))
		}
	}
	return lines
}

// hookFileVersion reads --hooks=<n> from a hook's arguments: 0 when the
// hook file passes none, as every file from before it did.
func hookFileVersion(args []string) (rest []string, n int, err error) {
	fs := flags(verbHook)
	v := fs.Int("hooks", 0, "")
	rest, err = parse(fs, args)
	if err == nil && *v < 0 {
		err = usagef(verbHook, "--hooks must be 0 or more")
	}
	return rest, *v, err
}
