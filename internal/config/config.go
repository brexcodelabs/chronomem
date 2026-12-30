// Package config lê o ambiente. Segredo chega sempre por arquivo, nunca pelo valor da variável.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
)

// AppRole é o papel do servidor no banco, sem DDL. Só a migração usa o dono.
const AppRole = "chronomem_app"

var ErrNotSet = errors.New("não configurado")

// DatabaseURL monta o endereço do banco; devolve ErrNotSet se CHRONOMEM_DB_HOST estiver vazio.
func DatabaseURL(getenv func(string) string) (string, error) {
	host := getenv("CHRONOMEM_DB_HOST")
	if host == "" {
		return "", fmt.Errorf("CHRONOMEM_DB_HOST: %w", ErrNotSet)
	}
	password, err := Secret(getenv, "CHRONOMEM_DB_PASSWORD_FILE")
	if err != nil {
		return "", err
	}
	u := url.URL{Scheme: "postgres", Host: net.JoinHostPort(host, valueOr(getenv("CHRONOMEM_DB_PORT"), "5432")),
		User: url.UserPassword(valueOr(getenv("CHRONOMEM_DB_USER"), "chronomem"), password),
		Path: "/" + valueOr(getenv("CHRONOMEM_DB_NAME"), "chronomem")}
	return u.String(), nil
}

// Secret lê o arquivo apontado pela variável name.
func Secret(getenv func(string) string, name string) (string, error) {
	path := getenv(name)
	if path == "" {
		return "", fmt.Errorf("%s: %w", name, ErrNotSet)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	value := strings.TrimSpace(string(raw))
	if value == "" {
		return "", fmt.Errorf("%s: o arquivo %s está vazio", name, path)
	}
	return value, nil
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
