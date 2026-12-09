package main

import (
	"testing"

	"github.com/emiago/sipgo/sip"
)

// Agil Telecom (VoipSwitch) manda o esquema em maiúsculas; o sipgo só aceita "Digest ".
func TestNormalizeDigestChallenge(t *testing.T) {
	res := sip.NewResponse(401, "Unauthorized")
	res.AppendHeader(sip.NewHeader("WWW-Authenticate", `DIGEST realm="VoipSwitch", nonce="abc"`))
	res.AppendHeader(sip.NewHeader("Proxy-Authenticate", `digest realm="x", nonce="y"`))
	normalizeDigestChallenge(res)

	if got := res.GetHeader("WWW-Authenticate").Value(); got != `Digest realm="VoipSwitch", nonce="abc"` {
		t.Fatalf("WWW-Authenticate = %q", got)
	}
	if got := res.GetHeader("Proxy-Authenticate").Value(); got != `Digest realm="x", nonce="y"` {
		t.Fatalf("Proxy-Authenticate = %q", got)
	}
	if n := len(res.GetHeaders("WWW-Authenticate")); n != 1 {
		t.Fatalf("WWW-Authenticate duplicado: %d", n)
	}

	ok := sip.NewResponse(401, "Unauthorized")
	ok.AppendHeader(sip.NewHeader("WWW-Authenticate", `Digest realm="3cx", nonce="n"`))
	normalizeDigestChallenge(ok)
	if got := ok.GetHeader("WWW-Authenticate").Value(); got != `Digest realm="3cx", nonce="n"` {
		t.Fatalf("Digest correto foi alterado: %q", got)
	}
}
