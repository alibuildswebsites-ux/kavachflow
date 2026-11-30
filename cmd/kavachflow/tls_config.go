package main

import (
	"errors"
	"strings"
)

// validateTLSMode ensures production traffic is protected either by TLS in
// this process or by an explicitly trusted reverse proxy in front of a
// loopback-only listener. A proxy-termination declaration must never permit
// a plain-HTTP listener on a public interface.
func validateTLSMode(environment, bindAddress, certFile, keyFile, terminatedByProxy string) error {
	certFile = strings.TrimSpace(certFile)
	keyFile = strings.TrimSpace(keyFile)
	terminatedByProxy = strings.TrimSpace(terminatedByProxy)
	if (certFile == "") != (keyFile == "") {
		return errors.New("TLS certificate and key must be configured together")
	}
	if terminatedByProxy != "" && terminatedByProxy != "true" && terminatedByProxy != "false" {
		return errors.New("KAVACHFLOW_TLS_TERMINATED must be true or false")
	}
	if terminatedByProxy == "true" {
		if environment != "production" {
			return errors.New("KAVACHFLOW_TLS_TERMINATED is supported only in production")
		}
		if !isLoopbackBindAddress(bindAddress) {
			return errors.New("TLS-terminated production deployments must bind the API to loopback")
		}
		if certFile != "" || keyFile != "" {
			return errors.New("configure either reverse-proxy TLS termination or local TLS certificates, not both")
		}
		return nil
	}
	if environment == "production" && certFile == "" {
		return errors.New("production startup requires TLS certificate/key or KAVACHFLOW_TLS_TERMINATED=true on a loopback listener")
	}
	return nil
}

func isLoopbackBindAddress(value string) bool {
	switch strings.TrimSpace(value) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}
