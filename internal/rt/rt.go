// Package rt embeds the runtime sources that are compiled into every
// generated extension module.
package rt

import _ "embed"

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

// Files returns the runtime sources by file name.
func Files() map[string]string {
	return map[string]string{
		"ngp.h":       header,
		"ngp_types.h": types,
		"ngp_api.h":   api,
		"ngp_rt.c":    csrc,
		"ngp_rt.go":   gosrc,
	}
}
