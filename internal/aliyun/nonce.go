package aliyun

import (
	"crypto/rand"
	"fmt"
)

// signatureNonce is the same version 4 UUID format used by the built-in signer.
func signatureNonce() string {
	var random [16]byte
	_, _ = rand.Read(random[:])
	random[6] = random[6]&0x0f | 0x40
	random[8] = random[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", random[:4], random[4:6], random[6:8], random[8:10], random[10:])
}
