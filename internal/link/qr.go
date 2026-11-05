package link

import (
	"bytes"
	"io"
	"strings"

	"github.com/mdp/qrterminal/v3"
	"rsc.io/qr"
)

// printQR draws text as a QR code made of half-block characters (two QR rows
// per terminal line), so it fits a normal terminal window.
func printQR(w io.Writer, text string) {
	qrterminal.GenerateHalfBlock(text, qr.L, w)
}

// qrLines is printQR's output as lines, without the final empty one.
func qrLines(text string) []string {
	var b bytes.Buffer
	printQR(&b, text)
	return strings.Split(strings.TrimRight(b.String(), nl), nl)
}

const nl = string(rune(10))
