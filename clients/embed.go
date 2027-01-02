// Package clients embute o que o servidor entrega para ligar um agente.
package clients

import _ "embed"

//go:embed directive.md
var Directive string

//go:embed ligar.sh
var Installer string
