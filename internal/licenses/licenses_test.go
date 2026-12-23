package licenses

import (
	"flag"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "rewrite modules.txt from vendor/")

var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents)`)

// collect joins the license files of a vendor folder, in the order of their paths.
func collect(vendor fs.FS) (string, error) {
	var text strings.Builder
	err := fs.WalkDir(vendor, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !licenseFile.MatchString(entry.Name()) || path.Ext(name) == ".go" {
			return err
		}
		contents, err := fs.ReadFile(vendor, name)
		if err != nil {
			return err
		}
		text.WriteString(section(name, strings.TrimRight(string(contents), "\n")+"\n"))
		return nil
	})
	return text.String(), err
}

func TestModulesMatchVendor(t *testing.T) {
	// Arrange
	expected, err := collect(os.DirFS("../../vendor"))
	require.NoError(t, err)
	if *update {
		require.NoError(t, os.WriteFile("modules.txt", []byte(expected), 0o600))
		return
	}

	// Assert
	assert.Equal(t, expected, modules, "modules.txt does not match vendor/: run make licenses")
}

func TestEveryVendoredModuleHasItsLicense(t *testing.T) {
	// Arrange
	list, err := os.ReadFile("../../vendor/modules.txt")
	require.NoError(t, err)

	for line := range strings.Lines(string(list)) {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "#" {
			continue
		}
		// A module of which no package is used is listed without being vendored.
		if _, err := os.Stat("../../vendor/" + fields[1]); err != nil {
			continue
		}

		// Assert
		assert.Regexp(t, `(?mi)^==== `+regexp.QuoteMeta(fields[1])+`/(licen[cs]e|copying)`, Text())
	}
}

func TestTextNamesTheStandardLibrary(t *testing.T) {
	assert.Contains(t, Text(), "==== Go standard library ====\n\nCopyright 2009 The Go Authors.")
}
