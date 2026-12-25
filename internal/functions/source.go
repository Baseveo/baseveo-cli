// Package functions reads the edge functions of a project, bundles them and sends them to the
// administration routes of a stack.
package functions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/baseveo/baseveo-cli/internal/project"
)

// Folder holds one folder for each function, and those whose name starts with _ for shared code.
const Folder = project.Folder + "/functions"

const (
	settingsFile = "function.json"
	assetsFolder = "assets"
	sharedFolder = "_shared"
	// LockFile pins every npm and JSR package of the project's functions.
	LockFile = "deno.lock"
)

// entries are the files a function starts from, the first found.
var entries = []string{"index.ts", "index.tsx", "index.js"}

// ErrNone reports a project without functions.
var ErrNone = errors.New("no function in " + Folder + ": create one with baseveo functions new <name>")

var (
	validName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	reserved  = []string{"admin", "executions", "healthz", "readyz"}
	// typeImport matches the imports that disappear with the types: they load nothing.
	typeImport = regexp.MustCompile(`(?m)^\s*import\s+type\s[^;'"]*from\s*(?:'[^'\n]*'|"[^"\n]*")\s*;?`)
	importing  = regexp.MustCompile(`\bimport\b|\bexport\b[^;(]*\bfrom\b`)
)

// CheckName refuses a name that the service would refuse.
func CheckName(name string) error {
	if !validName.MatchString(name) || slices.Contains(reserved, name) {
		return fmt.Errorf("%q cannot name a function: use up to 63 lowercase letters, digits and dashes, starting with a letter, and not %s",
			name, strings.Join(reserved, ", "))
	}
	return nil
}

// Source is one function as its folder holds it.
type Source struct {
	Name string
	// Entry is the path of its first file, from the functions folder.
	Entry string
	// Settings is function.json, or an empty object: the service completes and checks it.
	Settings json.RawMessage
	// Files are the texts kept with the version, by their path from the functions folder.
	Files map[string]string
	// Assets are the files the function reads, by their path from its assets folder.
	Assets map[string][]byte
}

// Names lists the functions of the project under root.
func Names(root string) ([]string, error) {
	found, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(Folder)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", Folder, err)
	}
	var names []string
	for _, entry := range found {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "_") || strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" {
			continue
		}
		if err := CheckName(entry.Name()); err != nil {
			return nil, fmt.Errorf("%s: %w", Folder, err)
		}
		names = append(names, entry.Name())
	}
	return names, nil
}

// Read reads a function of the project under root. Files whose name starts with a dot, such as
// .env, never leave the machine.
func Read(root, name string) (Source, error) {
	if err := CheckName(name); err != nil {
		return Source{}, err
	}
	folder := filepath.Join(root, filepath.FromSlash(Folder))
	source := Source{Name: name, Settings: json.RawMessage("{}"), Files: map[string]string{}, Assets: map[string][]byte{}}
	if _, err := os.Stat(filepath.Join(folder, name)); errors.Is(err, fs.ErrNotExist) {
		return Source{}, fmt.Errorf("there is no %s/%s: create it with baseveo functions new %s", Folder, name, name)
	}
	if err := walk(folder, name, func(file string, content []byte) error {
		if asset, found := strings.CutPrefix(file, name+"/"+assetsFolder+"/"); found {
			source.Assets[asset] = content
			return nil
		}
		return source.add(file, content)
	}); err != nil {
		return Source{}, err
	}
	if settings, found := source.Files[name+"/"+settingsFile]; found {
		var object map[string]json.RawMessage
		if err := json.Unmarshal([]byte(settings), &object); err != nil {
			return Source{}, fmt.Errorf("%s/%s/%s is not a JSON object: %w", Folder, name, settingsFile, err)
		}
		source.Settings = json.RawMessage(settings)
	}
	for _, entry := range entries {
		if _, found := source.Files[name+"/"+entry]; found {
			source.Entry = name + "/" + entry
			break
		}
	}
	if source.Entry == "" {
		return Source{}, fmt.Errorf("%s/%s has no index.ts", Folder, name)
	}
	err := source.addShared(folder)
	return source, err
}

// addShared keeps what the function imports from outside its folder.
func (source *Source) addShared(folder string) error {
	for _, content := range source.Files {
		if !strings.Contains(content, sharedFolder) {
			continue
		}
		if _, err := os.Stat(filepath.Join(folder, sharedFolder)); err != nil {
			break
		}
		if err := walk(folder, sharedFolder, source.add); err != nil {
			return err
		}
		break
	}
	if source.Alone() {
		return nil
	}
	for _, name := range []string{"deno.json", "deno.jsonc", LockFile} {
		content, err := os.ReadFile(filepath.Join(folder, name)) //nolint:gosec // the user picks their own project root
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s/%s: %w", Folder, name, err)
		}
		if err := source.add(name, content); err != nil {
			return err
		}
	}
	return nil
}

func (source *Source) add(file string, content []byte) error {
	if !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return fmt.Errorf("%s/%s is not a text: put the files that a function reads in its %s folder", Folder, file, assetsFolder)
	}
	source.Files[file] = string(content)
	return nil
}

func walk(folder, name string, add func(file string, content []byte) error) error {
	return filepath.WalkDir(filepath.Join(folder, name), func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("read %s/%s: %w", Folder, name, err)
		}
		if strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(folder, file)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		// A link could lead to a file that nobody meant to publish.
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s/%s is not a regular file", Folder, relative)
		}
		content, err := os.ReadFile(file) //nolint:gosec // a regular file of the user's own project
		if err != nil {
			return fmt.Errorf("read %s/%s: %w", Folder, relative, err)
		}
		return add(relative, content)
	})
}

// Alone tells whether the entry imports nothing: it runs as it is written, without a bundle.
func (source Source) Alone() bool {
	if strings.HasSuffix(source.Entry, ".tsx") {
		return false
	}
	return !importing.MatchString(typeImport.ReplaceAllString(source.Files[source.Entry], ""))
}

// Access is the access rule that function.json names.
func (source Source) Access() string {
	var settings struct {
		Access string `json:"access"`
	}
	if err := json.Unmarshal(source.Settings, &settings); err != nil || settings.Access == "" {
		return "user"
	}
	return settings.Access
}

// Restore writes the files of a version under root. It never replaces a file that differs.
func Restore(root string, name string, files map[string]string, assets map[string][]byte) error {
	folder, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open the project: %w", err)
	}
	defer func() { _ = folder.Close() }()
	contents := map[string][]byte{}
	for file, content := range files {
		contents[path.Join(Folder, file)] = []byte(content)
	}
	for file, content := range assets {
		contents[path.Join(Folder, name, assetsFolder, file)] = content
	}
	for file, content := range contents {
		present, err := folder.ReadFile(file)
		if err == nil && !bytes.Equal(present, content) {
			return fmt.Errorf("%s is not the one of this version: move or remove it first; nothing was written", file)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	for file, content := range contents {
		if err := folder.MkdirAll(path.Dir(file), 0o755); err != nil {
			return err
		}
		if err := folder.WriteFile(file, content, 0o644); err != nil {
			return err
		}
	}
	return nil
}
