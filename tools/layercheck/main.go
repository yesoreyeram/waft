// Command layercheck enforces the Waft layer rule: a module may import only
// modules in lower layers, plus its own parent module (for example
// extract/jq may import extract).
//
// Layers are declared in layers.json at the repository root. Every module in
// go.work must be declared there, except the tools listed under "tools".
//
// Usage, from the repository root:
//
//	go run ./tools/layercheck
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// modulePrefix is the import path prefix shared by every Waft module.
const modulePrefix = "github.com/yesoreyeram/waft/"

// Config is the content of layers.json.
type Config struct {
	// Modules maps a module name (its path after modulePrefix) to its layer.
	Modules map[string]int `json:"modules"`
	// Tools lists module names that are exempt from the layer rule.
	// No layered module may import a tool.
	Tools []string `json:"tools"`
}

// Violation describes one import that breaks the layer rule.
type Violation struct {
	Module string
	Dep    string
	Reason string
}

func (v Violation) String() string {
	return fmt.Sprintf("%s imports %s: %s", v.Module, v.Dep, v.Reason)
}

func main() {
	if err := run("."); err != nil {
		fmt.Fprintln(os.Stderr, "layercheck:", err)
		os.Exit(1)
	}
}

func run(root string) error {
	cfg, err := loadConfig(filepath.Join(root, "layers.json"))
	if err != nil {
		return err
	}
	dirs, err := workspaceDirs(root)
	if err != nil {
		return err
	}

	var violations []Violation
	for _, dir := range dirs {
		modPath, err := modulePath(filepath.Join(dir, "go.mod"))
		if err != nil {
			return err
		}
		name, ok := strings.CutPrefix(modPath, modulePrefix)
		if !ok {
			return fmt.Errorf("module %s is outside %s", modPath, modulePrefix)
		}
		if isTool(cfg, name) {
			continue
		}
		deps, err := moduleDeps(dir)
		if err != nil {
			return err
		}
		vs, err := Check(cfg, name, deps)
		if err != nil {
			return err
		}
		violations = append(violations, vs...)
	}

	if len(violations) == 0 {
		fmt.Printf("layercheck: %d modules checked, no violations\n", len(dirs))
		return nil
	}
	for _, v := range violations {
		fmt.Fprintln(os.Stderr, v)
	}
	return fmt.Errorf("%d layer violations", len(violations))
}

// Check returns the layer violations for module name, given the module paths
// of all its dependencies (non-Waft paths are ignored).
func Check(cfg Config, name string, deps []string) ([]Violation, error) {
	layer, ok := cfg.Modules[name]
	if !ok {
		return nil, fmt.Errorf("module %q is not declared in layers.json", name)
	}

	var out []Violation
	seen := map[string]bool{}
	for _, dep := range deps {
		depName, ok := strings.CutPrefix(dep, modulePrefix)
		if !ok || depName == name || seen[depName] {
			continue
		}
		seen[depName] = true

		switch {
		case isTool(cfg, depName):
			out = append(out, Violation{name, depName, "modules must not import tools"})
		case strings.HasPrefix(name, depName+"/"):
			// A submodule may import its parent module.
		default:
			depLayer, ok := cfg.Modules[depName]
			if !ok {
				out = append(out, Violation{name, depName, "dependency is not declared in layers.json"})
				continue
			}
			if depLayer >= layer {
				out = append(out, Violation{name, depName,
					fmt.Sprintf("layer %d may only import lower layers, %s is layer %d", layer, depName, depLayer)})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dep < out[j].Dep })
	return out, nil
}

func isTool(cfg Config, name string) bool {
	for _, t := range cfg.Tools {
		if t == name {
			return true
		}
	}
	return false
}

func loadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// workspaceDirs returns the directories listed in go.work.
func workspaceDirs(root string) ([]string, error) {
	out, err := goCmd(root, "work", "edit", "-json")
	if err != nil {
		return nil, err
	}
	var work struct {
		Use []struct{ DiskPath string }
	}
	if err := json.Unmarshal(out, &work); err != nil {
		return nil, fmt.Errorf("parse go work edit -json: %w", err)
	}
	dirs := make([]string, 0, len(work.Use))
	for _, u := range work.Use {
		dirs = append(dirs, filepath.Join(root, u.DiskPath))
	}
	return dirs, nil
}

// modulePath reads the module directive from a go.mod file.
func modulePath(goMod string) (string, error) {
	f, err := os.Open(goMod)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if path, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "module "); ok {
			return strings.Trim(strings.TrimSpace(path), `"`), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("%s: no module directive", goMod)
}

// moduleDeps lists the module paths of every package the module's packages
// (including tests) depend on.
func moduleDeps(dir string) ([]string, error) {
	out, err := goCmd(dir, "list", "-deps", "-test", "-f", "{{with .Module}}{{.Path}}{{end}}", "./...")
	if err != nil {
		return nil, err
	}
	var deps []string
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			deps = append(deps, line)
		}
	}
	return deps, nil
}

func goCmd(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if strings.Contains(msg, "matched no packages") {
			return nil, nil
		}
		return nil, errors.Join(fmt.Errorf("go %s in %s", strings.Join(args, " "), dir), errors.New(msg), err)
	}
	return out, nil
}
