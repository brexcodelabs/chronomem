package server

import (
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/brexcodelabs/chronomem/clients"
)

const downloadTimeout = 5 * time.Minute // o prazo geral do servidor não basta para o programa em uma rede lenta

// unameOf traduz o sistema em que o servidor foi compilado para o que `uname -sm` responde na máquina do agente.
var unameOf = map[string]string{"linux/amd64": "Linux x86_64", "linux/arm64": "Linux aarch64", "darwin/arm64": "Darwin arm64"}

// installer entrega o script que liga um agente. Não leva segredo: o código da conexão vai no comando que a pessoa copia do painel.
func (s *Server) installer(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	script := strings.NewReplacer("__URL__", s.origin, "__SISTEMA__", unameOf[runtime.GOOS+"/"+runtime.GOARCH],
		"__DIRETIVA__", strings.TrimSpace(clients.Directive)).Replace(clients.Installer)
	_, _ = w.Write([]byte(script)) // só falha se o cliente já desconectou
}

// binary entrega o próprio programa do servidor, que é o mesmo da máquina dos agentes.
func (s *Server) binary(w http.ResponseWriter, r *http.Request) {
	path, err := os.Executable()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(downloadTimeout)); err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, path)
}
