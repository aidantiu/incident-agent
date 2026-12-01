package eval

import (
	"bytes"
	"io"
)

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

var errNoCanned = errString("case has no canned answer")

type errString string

func (e errString) Error() string { return string(e) }
