/*
Copyright IBM Corp. All Rights Reserved.

SPDX-License-Identifier: Apache-2.0
*/

package integration_test

// TLS integration tests for the explorer ↔ sidecar gRPC connection.
//
// These tests mirror the approach used by the fabric-x-committer container
// tests (docker/test/container_test.go): the committer test-node image is
// started with every SC_*_TLS_MODE env var set to the target mode so that
// all internal services, including the sidecar, run with that TLS level.
// The generated PKI artifacts are then copied out of the running container
// via "docker cp" so that the in-process explorer can be pointed at the
// correct CA cert (and, for mtls, client cert + key).
//
// Cert paths inside the container follow the cryptogen layout:
//
//	/root/artifacts/
//	  peerOrganizations/
//	    peer-org-0.com/
//	      msp/tlscacerts/tlspeer-org-0-CA-cert.pem         ← CA (for tls + mtls)
//	      peers/sidecar/tls/server.crt                     ← sidecar server cert
//	      users/client@peer-org-0.com/tls/client.crt       ← client cert (mtls)
//	      users/client@peer-org-0.com/tls/client.key       ← client key  (mtls)

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/LF-Decentralized-Trust-labs/fabric-x-block-explorer/pkg/config"
	"github.com/Chaguar/committer/utils/connection"
	"github.com/Chaguar/committer/utils/testdb"
)

const (
	// containerArtifactsPath is the path to the PKI artifacts inside the test-node container.
	containerArtifactsPath = "/root/artifacts"

	// peerOrg is the peer organisation directory used by the test-node cryptogen.
	peerOrg = "peer-org-0.com"
)

// tlsTestContainerName returns a unique container name per TLS mode so that
// tls and mtls sub-tests can run without name collisions.
func tlsTestContainerName(mode string) string {
	return "sc_test_explorer_tls_" + mode
}

// TestExplorerWithCommitterTestNodeTLS verifies that the explorer can stream
// blocks from the sidecar over both one-way TLS ("tls") and mutual TLS ("mtls").
//
//nolint:paralleltest // integration test: sequential by design.
func TestExplorerWithCommitterTestNodeTLS(t *testing.T) {
	for _, tlsMode := range []string{
		connection.OneSideTLSMode, // "tls"
		connection.MutualTLSMode,  // "mtls"
	} {
		tlsMode := tlsMode
		t.Run("sidecar_tls_mode_"+tlsMode, func(t *testing.T) {
			//nolint:paralleltest // integration test: sequential by design.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
			t.Cleanup(cancel)

			// Step 1: start the test-node with TLS enabled on all services.
			sidecarPort, artifactsDir := startTestNodeContainerWithTLS(t, tlsMode)
			t.Logf("committer test node ready (TLS=%s) — sidecar mapped to host port %s", tlsMode, sidecarPort)

			// Step 2: provision a fresh DB for the explorer.
			dbConn := testdb.PrepareTestEnv(t)
			dbEndpoint := dbConn.Endpoints[0]

			// Step 3: free port for the explorer REST server.
			restPort := freePort(t)

			// Step 4: build TLS client config from the extracted artifacts.
			sidecarPortInt := mustParsePort(t, sidecarPort)
			tlsCfg := buildSidecarTLSConfig(t, artifactsDir, tlsMode)

			cfg := &config.Config{
				DB: config.DBConfig{
					Endpoints: []*connection.Endpoint{dbEndpoint},
					User:      dbConn.User,
					Password:  dbConn.Password,
					DBName:    dbConn.Database,
				},
				Sidecar: config.SidecarConfig{
					Connection: connection.ClientConfig{
						Endpoint: &connection.Endpoint{Host: "localhost", Port: sidecarPortInt},
						TLS:      tlsCfg,
					},
				},
				Buffer: config.BufferConfig{
					RawChannelSize:  config.DefaultRawChannelSize,
					ProcChannelSize: config.DefaultProcChannelSize,
				},
				Workers: config.WorkerConfig{
					ProcessorCount: config.DefaultProcessorCount,
					WriterCount:    config.DefaultWriterCount,
				},
				Server: config.ServerConfig{
					REST: config.RESTConfig{
						Endpoint: connection.Endpoint{Host: "127.0.0.1", Port: restPort},
					},
				},
			}

			startExplorerAndRunSmokeTests(t, ctx, cfg, restPort)
		})
	}
}

// startTestNodeContainerWithTLS starts the all-in-one committer test-node image
// with every SC_*_TLS_MODE env var set to tlsMode, waits for the sidecar gRPC
// port to be reachable, then copies the PKI artifacts out of the container into
// a temporary directory on the host.
//
// It returns the host-mapped sidecar port string and the path to the artifacts dir.
func startTestNodeContainerWithTLS(t *testing.T, tlsMode string) (sidecarHostPort, artifactsDir string) {
	t.Helper()

	name := tlsTestContainerName(tlsMode)

	// Remove any leftover container from a previous run.
	_ = exec.Command("docker", "rm", "-f", name).Run()

	// All SC_*_TLS_MODE vars are set to the requested mode.
	// This follows the same env-var pattern as the committer's own
	// startCommitter() in docker/test/container_test.go.
	tlsEnv := []string{
		"-e", "SC_COORDINATOR_SERVER_TLS_MODE=" + tlsMode,
		"-e", "SC_COORDINATOR_VERIFIER_TLS_MODE=" + tlsMode,
		"-e", "SC_COORDINATOR_VALIDATOR_COMMITTER_TLS_MODE=" + tlsMode,
		"-e", "SC_COORDINATOR_MONITORING_TLS_MODE=" + tlsMode,
		"-e", "SC_QUERY_SERVER_TLS_MODE=" + tlsMode,
		"-e", "SC_QUERY_MONITORING_TLS_MODE=" + tlsMode,
		"-e", "SC_SIDECAR_SERVER_TLS_MODE=" + tlsMode,
		"-e", "SC_SIDECAR_MONITORING_TLS_MODE=" + tlsMode,
		"-e", "SC_SIDECAR_COMMITTER_TLS_MODE=" + tlsMode,
		"-e", "SC_VC_SERVER_TLS_MODE=" + tlsMode,
		"-e", "SC_VC_MONITORING_TLS_MODE=" + tlsMode,
		"-e", "SC_VERIFIER_SERVER_TLS_MODE=" + tlsMode,
		"-e", "SC_SIDECAR_ORDERER_TLS_MODE=" + tlsMode,
		"-e", "SC_VERIFIER_MONITORING_TLS_MODE=" + tlsMode,
		"-e", "SC_SIDECAR_ORDERER_CONNECTION_TLS_MODE=" + tlsMode,
		"-e", "SC_ORDERER_SERVER_TLS_MODE=" + tlsMode,
		"-e", "SC_LOADGEN_SERVER_TLS_MODE=" + tlsMode,
		"-e", "SC_LOADGEN_MONITORING_TLS_MODE=" + tlsMode,
		"-e", "SC_LOADGEN_ORDERER_CLIENT_SIDECAR_CLIENT_TLS_MODE=" + tlsMode,
		"-e", "SC_LOADGEN_ORDERER_CLIENT_ORDERER_TLS_MODE=" + tlsMode,
	}

	baseArgs := []string{
		"run", "-d",
		"--name", name,
		"-p", "127.0.0.1::" + sidecarContainerPort,
	}
	args := append(baseArgs, tlsEnv...)
	args = append(args, testNodeImage(), "run", "db", "committer", "orderer", "loadgen")

	out, err := exec.Command("docker", args...).CombinedOutput()
	require.NoError(t, err, "docker run failed: %s", string(out))

	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", name).Run()
	})

	// Discover the host-mapped sidecar port.
	portOut, err := exec.Command(
		"docker", "inspect",
		"--format", fmt.Sprintf(`{{(index (index .NetworkSettings.Ports "%s/tcp") 0).HostPort}}`, sidecarContainerPort),
		name,
	).Output()
	require.NoError(t, err, "failed to inspect sidecar mapped port")
	sidecarHostPort = strings.TrimSpace(string(portOut))

	// Wait for the sidecar gRPC port to be reachable via TCP before attempting TLS.
	t.Logf("waiting for TLS sidecar to be reachable on port %s...", sidecarHostPort)
	sidecarAddr := net.JoinHostPort("127.0.0.1", sidecarHostPort)
	require.EventuallyWithT(t, func(ct *assert.CollectT) {
		conn, dialErr := net.DialTimeout("tcp", sidecarAddr, time.Second)
		if assert.NoError(ct, dialErr) {
			_ = conn.Close()
		}
	}, 3*time.Minute, 2*time.Second, "TLS sidecar port never became reachable")
	t.Log("TLS sidecar is reachable")

	// Copy the PKI artifacts out of the container so we can reference cert paths.
	artifactsDir = t.TempDir()
	cpOut, err := exec.Command(
		"docker", "cp",
		name+":"+containerArtifactsPath+"/.",
		artifactsDir,
	).CombinedOutput()
	require.NoError(t, err, "docker cp artifacts failed: %s", string(cpOut))
	t.Logf("artifacts copied to %s", artifactsDir)

	return sidecarHostPort, artifactsDir
}

// buildSidecarTLSConfig constructs the connection.TLSConfig the explorer needs
// to connect to the sidecar for the given TLS mode.
//
// Certificate layout mirrors NewServiceTLSConfig / OrgClientTLSConfig from
// github.com/Chaguar/committer/utils/test/connection.go.
func buildSidecarTLSConfig(t *testing.T, artifactsDir, mode string) connection.TLSConfig {
	t.Helper()

	caCert := filepath.Join(artifactsDir,
		"peerOrganizations", peerOrg, "msp", "tlscacerts",
		"tlspeer-org-0-CA-cert.pem",
	)

	switch mode {
	case connection.OneSideTLSMode:
		// Client verifies the sidecar's certificate using the CA cert only.
		return connection.TLSConfig{
			Mode:        connection.OneSideTLSMode,
			CACertPaths: []string{caCert},
		}

	case connection.MutualTLSMode:
		// Both sides verify — client also presents its own cert/key.
		clientTLSDir := filepath.Join(artifactsDir,
			"peerOrganizations", peerOrg, "users",
			"client@"+peerOrg, "tls",
		)
		return connection.TLSConfig{
			Mode:        connection.MutualTLSMode,
			CACertPaths: []string{caCert},
			CertPath:    filepath.Join(clientTLSDir, "client.crt"),
			KeyPath:     filepath.Join(clientTLSDir, "client.key"),
		}

	default:
		t.Fatalf("buildSidecarTLSConfig: unsupported mode %q", mode)
		return connection.TLSConfig{}
	}
}
