// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package tls

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

func TestLeafCertEmptyCNAndSAN(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	ca, err := GenerateCA("mattermost-plugin-ca", now, DefaultCAValidity)
	require.NoError(t, err)

	// 26-char SaaS namespace produces a 74-char SAN (>64-char X.509 CN limit).
	saasNS := "a1b2c3d4e5f6g7h8i9j0k1l2m3"
	san := mmv2alpha1.PluginSAN("com.mattermost.plugin-channel-export", saasNS)
	require.Greater(t, len(san), 64)

	leaf, err := MintLeaf(ca, san, now, DefaultLeafValidity)
	require.NoError(t, err)

	parsed, err := parseCertPEM(leaf.CertPEM)
	require.NoError(t, err)
	assert.Empty(t, parsed.Subject.CommonName, "X.509 CN must be empty")
	assert.Equal(t, []string{san}, parsed.DNSNames)
	assert.WithinDuration(t, now.Add(90*24*time.Hour), parsed.NotAfter, time.Second)

	// At day 0 and day 59, no renewal needed.
	renew, _ := NeedsRenewal(leaf.SecretData(), ca, san, now, DefaultRotateBefore)
	assert.False(t, renew)
	renew, _ = NeedsRenewal(leaf.SecretData(), ca, san, now.Add(59*24*time.Hour), DefaultRotateBefore)
	assert.False(t, renew)

	// At day 60 (30d remaining), renewal triggers.
	renew, _ = NeedsRenewal(leaf.SecretData(), ca, san, now.Add(60*24*time.Hour), DefaultRotateBefore)
	assert.True(t, renew)
}

func TestDualRootCARolloverAndMTLSHandshake(t *testing.T) {
	now := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	ca1, err := GenerateCA("mattermost-plugin-ca", now, DefaultCAValidity)
	require.NoError(t, err)
	assert.False(t, ca1.DualRootActive())

	pluginSAN := mmv2alpha1.PluginSAN("github", "mattermost")
	gatewaySAN := mmv2alpha1.CoreGatewayHost("mattermost")

	pluginLeaf1, err := MintLeaf(ca1, pluginSAN, now, DefaultLeafValidity)
	require.NoError(t, err)
	gatewayLeaf1, err := MintLeaf(ca1, gatewaySAN, now, DefaultLeafValidity)
	require.NoError(t, err)

	// Verify initial mTLS handshake under CA1.
	require.NoError(t, verifyMTLSHandshake(pluginLeaf1, gatewayLeaf1, pluginSAN))

	// Begin dual-root CA rollover: CA2 is active, CA1 remains in PrevCertPEM.
	ca2, err := BeginRollover(ca1, "mattermost-plugin-ca", now.Add(time.Hour), DefaultCAValidity)
	require.NoError(t, err)
	assert.True(t, ca2.DualRootActive())
	assert.Equal(t, int64(2), ca2.Generation)

	// Round-trip CABundle through SecretData/ParseCABundle.
	reparsed, err := ParseCABundle(ca2.SecretData())
	require.NoError(t, err)
	assert.True(t, reparsed.DualRootActive())
	assert.Equal(t, int64(2), reparsed.Generation)

	// Old leaf1 must trigger renewal under CA2.
	renew, _ := NeedsRenewal(pluginLeaf1.SecretData(), reparsed, pluginSAN, now.Add(time.Hour), DefaultRotateBefore)
	assert.True(t, renew)

	// Re-sign plugin leaf with CA2 (carries dual-root trust bundle), while gateway still holds leaf1 (signed by CA1).
	pluginLeaf2, err := MintLeaf(reparsed, pluginSAN, now.Add(time.Hour), DefaultLeafValidity)
	require.NoError(t, err)
	// Update gateway trust bundle to dual-root before gateway leaf rotates.
	gatewayLeaf1Dual := &LeafCert{
		CertPEM:        gatewayLeaf1.CertPEM,
		KeyPEM:         gatewayLeaf1.KeyPEM,
		TrustBundlePEM: reparsed.TrustBundlePEM(),
		NotAfter:       gatewayLeaf1.NotAfter,
	}
	require.NoError(t, verifyMTLSHandshake(pluginLeaf2, gatewayLeaf1Dual, pluginSAN),
		"mTLS handshake must succeed across CA1 gateway leaf and CA2 plugin leaf during dual-root rollover")

	// Complete rollover: drop CA1 after both leaves are on CA2.
	ca2Final := CompleteRollover(reparsed)
	assert.False(t, ca2Final.DualRootActive())
	pluginLeafFinal, err := MintLeaf(ca2Final, pluginSAN, now.Add(2*time.Hour), DefaultLeafValidity)
	require.NoError(t, err)
	gatewayLeafFinal, err := MintLeaf(ca2Final, gatewaySAN, now.Add(2*time.Hour), DefaultLeafValidity)
	require.NoError(t, err)
	require.NoError(t, verifyMTLSHandshake(pluginLeafFinal, gatewayLeafFinal, pluginSAN))
}

func verifyMTLSHandshake(serverLeaf, clientLeaf *LeafCert, serverSAN string) error {
	serverCert, err := tls.X509KeyPair(serverLeaf.CertPEM, serverLeaf.KeyPEM)
	if err != nil {
		return err
	}
	serverRoots := x509.NewCertPool()
	serverRoots.AppendCertsFromPEM(serverLeaf.TrustBundlePEM)

	clientCert, err := tls.X509KeyPair(clientLeaf.CertPEM, clientLeaf.KeyPEM)
	if err != nil {
		return err
	}
	clientRoots := x509.NewCertPool()
	clientRoots.AppendCertsFromPEM(clientLeaf.TrustBundlePEM)

	sConn, cConn := net.Pipe()
	defer sConn.Close()
	defer cConn.Close()

	srvTLS := tls.Server(sConn, &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    serverRoots,
		MinVersion:   tls.VersionTLS13,
	})
	cliTLS := tls.Client(cConn, &tls.Config{
		Certificates: []tls.Certificate{clientCert},
		RootCAs:      clientRoots,
		ServerName:   serverSAN,
		MinVersion:   tls.VersionTLS13,
	})

	errCh := make(chan error, 1)
	go func() {
		errCh <- srvTLS.Handshake()
	}()
	if err := cliTLS.Handshake(); err != nil {
		return err
	}
	return <-errCh
}
