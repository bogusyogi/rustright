package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/bogusyogi/rightkit/rundb"
)

// accountHome is the account's folder as the system knows it: HOME and LOCALAPPDATA differ from one app to the next.
func accountHome() (string, error) {
	who, err := user.Current()
	if err != nil || !filepath.IsAbs(who.HomeDir) {
		return "", fmt.Errorf("the system names no home folder for this account (%v)", err)
	}
	return who.HomeDir, nil
}

func ledgerFile() (string, error) {
	at, err := accountHome()
	if err != nil {
		return "", err
	}
	folder := map[string]string{"darwin": "Library/Application Support/RustRight/ledger", "windows": "AppData/Local/RustRight/ledger"}[runtime.GOOS]
	if folder == "" {
		folder = ".local/share/RustRight/ledger"
	}
	return filepath.Join(at, filepath.FromSlash(folder), "history.sqlite"), nil
}

// gateHomes are the homes to read: those asked for, else the one Gate itself would use. Nothing is searched for.
func gateHomes(asked []string) ([]string, error) {
	if len(asked) == 0 {
		at, err := accountHome()
		if err != nil {
			return nil, err
		}
		recorded := map[string]string{"darwin": "Library/RustRight", "windows": "AppData/Local/RustRight"}[runtime.GOOS]
		if recorded == "" {
			recorded = ".cache/RustRight"
		}
		var config struct {
			Home string `json:"home"`
		}
		raw, _ := os.ReadFile(filepath.Join(at, filepath.FromSlash(recorded), "config.json"))
		_ = json.Unmarshal(raw, &config)
		switch {
		case os.Getenv("GATE_HOME") != "":
			asked = []string{os.Getenv("GATE_HOME")}
		case filepath.IsAbs(config.Home):
			asked = []string{config.Home}
		default:
			asked = []string{filepath.Join(at, ".simple-gate")}
		}
	}
	var homes []string
	for _, home := range asked {
		real, err := filepath.Abs(home)
		if err == nil {
			real, err = filepath.EvalSymlinks(real)
		}
		if err != nil {
			return nil, fmt.Errorf("the Gate home %s cannot be read: %w", home, err)
		}
		if info, err := os.Stat(real); err != nil || !info.IsDir() {
			return nil, fmt.Errorf("the Gate home %s is no folder", home)
		}
		if !slices.Contains(homes, real) {
			homes = append(homes, real)
		}
	}
	return homes, nil
}

var errOutside = errors.New("it leads out of the Gate home")

// home reads one Gate home through os.Root, so that no link or junction in it leads anywhere else. Nothing here can write.
type home struct {
	path, origin string
	root         *os.Root
}

func openHome(path string) (*home, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	host, _, _ = strings.Cut(host, ".")
	return &home{path: path, origin: host + " " + runtime.GOOS + "/" + runtime.GOARCH + " " + rundb.Digest(filepath.ToSlash(path))[:8], root: root}, nil
}

// entries lists a folder of the home, links left out. A folder that is not there is empty.
func (h *home) entries(rel string) ([]os.DirEntry, error) {
	f, err := h.root.Open(filepath.FromSlash(rel))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	all, err := f.ReadDir(-1)
	all = slices.DeleteFunc(all, func(e os.DirEntry) bool { return e.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 })
	slices.SortFunc(all, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return all, err
}

func (h *home) read(rel string) ([]byte, error) { return h.root.ReadFile(filepath.FromSlash(rel)) }

// within is a path of Gate's records as a path in this home: Gate writes them whole, and a home may have been moved.
func (h *home) within(path string) string {
	path = strings.ReplaceAll(path, `\`, "/")
	if at := strings.LastIndex(path, "/jobs/"); at >= 0 {
		return path[at+1:]
	}
	return ""
}
