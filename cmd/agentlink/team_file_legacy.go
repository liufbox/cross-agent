//go:build !go1.24

package main

import "errors"

func teamFileBody(summary, name string) (string, error) {
	return "", errors.New("--file requires a Go 1.24 or later AgentLink build")
}
