package cloudlink

import (
	"bytes"
	"crypto/rand"
	"errors"

	"github.com/srcfl/ftw/go/protocol"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

// ErrNotLinked is a case signature asked for while the box has no live link.
var ErrNotLinked = errors.New("cloudlink: the box is not linked to FTW Cloud")

// SignCommunityCase signs a fix case for FTW Cloud's intake with cloud.key,
// under its own message type, so the service can tell an enrolled box sent
// it. It works whether or not the readable copy is on.
func (l *Link) SignCommunityCase(message []byte) (publicKey, signature []byte, err error) {
	snap := l.current()
	if snap.link == nil || snap.link.Ending || snap.key == nil || len(snap.pk) != cloudwire.PublicKeyBytes {
		return nil, nil, ErrNotLinked
	}
	signature, err = cloudwire.Sign(rand.Reader, snap.key, snap.home, protocol.CommunityCaseSignTag, message)
	if err != nil {
		return nil, nil, err
	}
	return bytes.Clone(snap.pk), signature, nil
}
