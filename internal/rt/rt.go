// Package rt embeds the runtime sources that are compiled into every
// generated extension module.
package rt

import (
	_ "embed"
	"fmt"
	"strings"
)

//go:embed _files/ngp.h
var header string

//go:embed _files/ngp_types.h
var types string

//go:embed _files/ngp_api.h
var api string

//go:embed _files/ngp_rt.c
var csrc string

//go:embed _files/ngp_rt.go
var gosrc string

//go:embed _files/ngp_py.go
var pysrc string

//go:embed _files/ngp_errors.py
var errorsPy string

//go:embed _files/ngp_async.py
var asyncPy string

// Files returns the runtime sources by file name. With usesPy they include
// support for package py, which the module must then depend on.
func Files(usesPy bool) map[string]string {
	files := map[string]string{
		"ngp.h":       header,
		"ngp_types.h": types,
		"ngp_api.h":   api,
		"ngp_rt.c":    csrc,
		"ngp_rt.go":   gosrc,
		"ngp_py.h":    cString("ngp_errors_src", errorsPy) + cString("ngp_async_src", asyncPy),
	}
	if usesPy {
		files["ngp_py.go"] = pysrc
	}
	return files
}

// cString defines a C string constant.
func cString(name, text string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "static const char %s[] =\n", name)
	quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "?", `\?`)
	for _, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		fmt.Fprintf(&b, "  \"%s\\n\"\n", quote.Replace(l))
	}
	b.WriteString(";\n")
	return b.String()
}
