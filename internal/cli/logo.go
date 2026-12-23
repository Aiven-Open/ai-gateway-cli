// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package cli

import (
	_ "embed"
	"encoding/base64"
	"strconv"
	"strings"
)

// logoPNG is the brand team's white Aiven logo, crab and wordmark, logoW by logoH pixels.
//
//go:embed aiven-logo.png
var logoPNG []byte

const logoW, logoH = 779, 192

// kittyLogoID is the id the logo has in kitty's memory, one other programs are unlikely to pick.
const kittyLogoID = 0x41495647

var (
	logoBase64 = base64.StdEncoding.EncodeToString(logoPNG)
	// kittyUnplace takes the logo off the screen; kittyDelete also frees it.
	kittyUnplace = "\x1b_Ga=d,d=i,i=" + strconv.Itoa(kittyLogoID) + ",q=2\x1b\\"
	kittyDelete  = "\x1b_Ga=d,d=I,i=" + strconv.Itoa(kittyLogoID) + ",q=2\x1b\\"
)

// logoCols is the logo's width in cells at rows tall, a cell being about twice as tall as it is wide.
func logoCols(rows int) int { return (2*rows*logoW + logoH - 1) / logoH }

// logoEscape draws the logo rows tall at the cursor. kitty's C=1 leaves the cursor where it was; iTerm2 moves it,
// so callers position the cursor again after. kitty shows the image kittyTransmit uploaded.
func logoEscape(proto imageProtocol, rows int) string {
	r := strconv.Itoa(rows)
	if proto == itermImages {
		return "\x1b]1337;File=inline=1;height=" + r + ";preserveAspectRatio=1:" + logoBase64 + "\a"
	}
	return "\x1b_Ga=p,C=1,i=" + strconv.Itoa(kittyLogoID) + ",r=" + r + ",q=2\x1b\\"
}

// kittyTransmit uploads the logo once per page. q=2 keeps kitty's replies out of the input; every chunk but the
// last is 4096 bytes, as the protocol requires.
var kittyTransmit = func() string {
	var b strings.Builder
	data := logoBase64
	for first := true; data != ""; first = false {
		chunk := data[:min(len(data), 4096)]
		data = data[len(chunk):]
		keys := "q=2,m=1"
		if data == "" {
			keys = "q=2,m=0"
		}
		if first {
			keys = "a=t,f=100,i=" + strconv.Itoa(kittyLogoID) + "," + keys
		}
		b.WriteString("\x1b_G" + keys + ";" + chunk + "\x1b\\")
	}
	return b.String()
}()
