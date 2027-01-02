// Package web embute a interface do painel. `npm run build` gera dist; sem ela o servidor sobe e o painel avisa que falta compilar.
package web

import "embed"

//go:embed all:dist
var Dist embed.FS
