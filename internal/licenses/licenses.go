// Package licenses holds the license texts of the code compiled into the CLI: a release is a
// single binary, so the texts these licenses require to come with it are printed by a command.
package licenses

import _ "embed"

// goLicense is a copy of the LICENSE file of the Go distribution, for the standard library.
//
//go:embed go.txt
var goLicense string

// modules is generated from vendor/ by make licenses.
//
//go:embed modules.txt
var modules string

// Text returns every license text, each under the name of what it covers.
func Text() string {
	return "The Baseveo CLI is licensed under Apache-2.0: https://github.com/Baseveo/baseveo-cli/blob/main/LICENSE\n" +
		"It contains the software below.\n" +
		section("Go standard library", goLicense) + modules
}

func section(name, text string) string {
	return "\n==== " + name + " ====\n\n" + text
}
