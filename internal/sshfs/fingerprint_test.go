package sshfs

import (
	"encoding/base64"
	"slices"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestSSHHostFingerprintFormats(t *testing.T) {
	bytes := make([]byte, 32)
	for i := range bytes {
		bytes[i] = byte(233 + i)
	}
	padded := base64.StdEncoding.EncodeToString(bytes)
	raw := base64.RawStdEncoding.EncodeToString(bytes)
	want := "SHA256:" + raw
	cases := []struct {
		input      string
		algorithms []string
	}{
		{"SHA256:" + raw, nil},
		{"SHA256:" + padded, nil},
		{"ssh-ed25519 255 " + padded, []string{ssh.KeyAlgoED25519}},
		{"ssh-ed25519 256 SHA256:" + raw, []string{ssh.KeyAlgoED25519}},
		{"SshHostKeyFingerprint = \"ssh-ed25519 255 " + padded + "\";", []string{ssh.KeyAlgoED25519}},
		{"ssh-rsa 2048 " + padded, []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}},
	}
	for _, tc := range cases {
		got, err := parseFingerprint(tc.input)
		if err != nil || got.digest != want || !slices.Equal(got.algorithms, tc.algorithms) {
			t.Errorf("parseFingerprint(%q) = %+v, %v", tc.input, got, err)
		}
	}
	for _, invalid := range []string{"*", "ssh-ed25519 255 *", "ssh-ed25519 255 ab:cd:ef", "SHA256:abc"} {
		if ValidFingerprint(invalid) {
			t.Errorf("accepted an invalid SHA-256 fingerprint %q", invalid)
		}
	}
}
