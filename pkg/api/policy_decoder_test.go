/*
Copyright IBM Corp. All Rights Reserved.

SPDX-License-Identifier: Apache-2.0
*/

package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"testing"

	commonpb "github.com/hyperledger/fabric-protos-go-apiv2/common"
	msppb "github.com/hyperledger/fabric-protos-go-apiv2/msp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/Chaguar/common/api/applicationpb"
)

// wrapPolicy builds the stored JSON wrapper {"policy_bytes":"<base64>"} for raw policy bytes.
func wrapPolicy(raw []byte) []byte {
	return []byte(`{"policy_bytes":"` + base64.StdEncoding.EncodeToString(raw) + `"}`)
}

func TestDecodePolicy(t *testing.T) {
	t.Parallel()

	t.Run("extracts fields from valid policy", func(t *testing.T) {
		t.Parallel()
		inner := "msp-id=org,broadcast,deliver,localhost:7050\n" +
			"SHA256\n" +
			"-----BEGIN CERTIFICATE-----\n" +
			"ABC\n" +
			"-----END CERTIFICATE-----\n"
		encoded := base64.StdEncoding.EncodeToString([]byte(inner))
		outer := []byte(`{"policy_bytes":"` + encoded + `"}`)

		dec := decodePolicy(outer)

		require.Len(t, dec.Certificates, 1)
		require.Len(t, dec.MspIDs, 1)
		assert.Equal(t, "org", dec.MspIDs[0])
		require.Len(t, dec.Endpoints, 1)
		assert.Equal(t, "localhost:7050", dec.Endpoints[0])
		assert.Equal(t, "SHA256", dec.HashAlgorithm)
	})

	t.Run("returns empty policy for invalid input", func(t *testing.T) {
		t.Parallel()
		dec := decodePolicy([]byte("not-json"))
		assert.Empty(t, dec.Certificates)
		assert.Empty(t, dec.MspIDs)
		assert.Empty(t, dec.Endpoints)
		assert.Empty(t, dec.HashAlgorithm)
	})
}

func TestDecodeNamespacePolicy(t *testing.T) {
	t.Parallel()

	t.Run("ECDSA threshold rule", func(t *testing.T) {
		t.Parallel()
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
		require.NoError(t, err)
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})

		raw, err := proto.Marshal(&applicationpb.NamespacePolicy{
			Rule: &applicationpb.NamespacePolicy_ThresholdRule{
				ThresholdRule: &applicationpb.ThresholdRule{Scheme: "ECDSA", PublicKey: keyPEM},
			},
		})
		require.NoError(t, err)

		dec := decodePolicy(wrapPolicy(raw))

		sum := sha256.Sum256(der)
		assert.Equal(t, "ECDSA threshold, key: SHA256:"+hex.EncodeToString(sum[:]), dec.PolicyExpression)
		require.Len(t, dec.PublicKeys, 1)
		assert.Contains(t, dec.PublicKeys[0], "-----BEGIN PUBLIC KEY-----")
		assert.Contains(t, dec.PublicKeys[0], "-----END PUBLIC KEY-----")
		assert.Empty(t, dec.Certificates)
	})

	t.Run("threshold rule with non-PEM key has no public key block", func(t *testing.T) {
		t.Parallel()
		raw, err := proto.Marshal(&applicationpb.NamespacePolicy{
			Rule: &applicationpb.NamespacePolicy_ThresholdRule{
				ThresholdRule: &applicationpb.ThresholdRule{Scheme: "eddsa", PublicKey: []byte{1, 2, 3}},
			},
		})
		require.NoError(t, err)

		dec := decodePolicy(wrapPolicy(raw))

		assert.Contains(t, dec.PolicyExpression, "EDDSA threshold, key: SHA256:")
		assert.Empty(t, dec.PublicKeys)
	})

	t.Run("MSP rule renders the signature policy", func(t *testing.T) {
		t.Parallel()
		role, err := proto.Marshal(&msppb.MSPRole{MspIdentifier: "Org1MSP", Role: msppb.MSPRole_MEMBER})
		require.NoError(t, err)
		nOutOf := &commonpb.SignaturePolicy_NOutOf{
			N: 1,
			Rules: []*commonpb.SignaturePolicy{
				{Type: &commonpb.SignaturePolicy_SignedBy{SignedBy: 0}},
			},
		}
		spe, err := proto.Marshal(&commonpb.SignaturePolicyEnvelope{
			Rule: &commonpb.SignaturePolicy{Type: &commonpb.SignaturePolicy_NOutOf_{NOutOf: nOutOf}},
			Identities: []*msppb.MSPPrincipal{
				{PrincipalClassification: msppb.MSPPrincipal_ROLE, Principal: role},
			},
		})
		require.NoError(t, err)
		raw, err := proto.Marshal(&applicationpb.NamespacePolicy{
			Rule: &applicationpb.NamespacePolicy_MspRule{MspRule: spe},
		})
		require.NoError(t, err)

		dec := decodePolicy(wrapPolicy(raw))

		assert.Equal(t, "1-of(Org1MSP.member)", dec.PolicyExpression)
		assert.Empty(t, dec.PublicKeys)
	})

	t.Run("garbage input degrades gracefully", func(t *testing.T) {
		t.Parallel()
		inputs := [][]byte{
			nil,
			{0xff, 0xff, 0xff},
			[]byte("plain text, not a proto"),
			{0x0a, 0x03, 'a', 'b', 'c'},             // threshold rule that is not a valid ThresholdRule
			{0x0a, 0x05, 0x0a, 0x03, 'x', 'y', 'z'}, // threshold rule with scheme "xyz"
			{0x12, 0x02, 0x08, 0x01},                // MSP rule that is not a signature policy
			{0x0a, 0xff, 0x7f, 0x01},                // truncated length-delimited field
		}
		for _, raw := range inputs {
			var dec decodedPolicy
			require.NotPanics(t, func() { dec = decodePolicy(wrapPolicy(raw)) })
			assert.Empty(t, dec.PolicyExpression)
			assert.Empty(t, dec.PublicKeys)
		}
	})
}
