// Package mcpspec embute a especificação das tools, que é a mesma lida pelos testes de contrato.
package mcpspec

import _ "embed"

//go:embed tools.json
var Tools []byte
