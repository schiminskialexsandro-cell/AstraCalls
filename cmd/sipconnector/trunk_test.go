package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

func TestTrunkFormats(t *testing.T) {
	casos := []struct{ in, fmt, did, want string }{
		{"5541999998888", dialBrNacional, "", "041999998888"},
		{"551030000013", dialBrNacional, "", "01030000013"},
		{"041999998888", dialBrNacional, "", "041999998888"},
		{"41999998888", dialBrNacional, "", "041999998888"},           // celular sem 55
		{"1030000013", dialBrNacional, "", "01030000013"},             // fixo sem 55
		{"08001234567", dialBrNacional, "", "08001234567"},            // 0800 fica
		{"999998888", dialBrNacional, "551030000012", "010999998888"}, // local: DDD do DID
		{"99998888", dialBrNacional, "552030000012", "02099998888"},   // fixo local: DDD do DID
		{"99998888", dialBrNacional, "", "99998888"},
		{"*100", dialBrNacional, "", "*100"},
		{"5541999998888", dialE164, "", "5541999998888"},
		{"5541999998888", "", "", "5541999998888"},
	}
	for _, c := range casos {
		if got := formatDial(c.in, c.fmt, c.did); got != c.want {
			t.Errorf("formatDial(%q,%q) = %q, quer %q", c.in, c.fmt, got, c.want)
		}
	}
	if got := callerID("551030000013", dialBrNacional); got != "1030000013" {
		t.Errorf("callerID br = %q", got)
	}
	if got := callerID("+55 10 3000-0013", dialE164); got != "551030000013" {
		t.Errorf("callerID e164 = %q", got)
	}
	if !sameNumber("1030000013", "551030000013") || sameNumber("1030000013", "1030000014") || sameNumber("", "") {
		t.Error("sameNumber")
	}
}

func TestTrunkNormalize(t *testing.T) {
	filho := Line{ID: "inbox7", AccountID: 7, Trunk: "inbox7"}
	if filho.normalize(nil) == nil {
		t.Error("tronco dela mesma deveria falhar")
	}
	filho = Line{ID: "inbox7", AccountID: 7, Trunk: "plataforma", Agents: []Agent{{Email: "a@b", Extension: "1"}}}
	if filho.normalize(nil) == nil {
		t.Error("cliente com ramal deveria falhar")
	}
	filho = Line{ID: "inbox7", AccountID: 7, Trunk: "plataforma", DID: "551030000013"}
	if err := filho.normalize(nil); err != nil || filho.Mode != modeRegisterOut {
		t.Errorf("cliente sem usuário/host deveria valer: %v", err)
	}
	ruim := Line{ID: "x", AccountID: 1, User: "u", Host: "h", DialFormat: "outro"}
	if ruim.normalize(nil) == nil {
		t.Error("dialFormat inválido deveria falhar")
	}
}

// Agil: uma conta (um registro) para vários clientes, bina e entrada por número.
func TestTrunkEndToEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pbx := startFakePBX(t, ctx)
	pbx.upperDigest = true
	login := "1030000012_EXEMPLO"
	pbx.creds = map[string][2]string{login: {login, "s"}, "1030000013": {login, "s"}}
	s := startConnector(t, ctx)

	// como o AstraChat manda: tronco sem conta nem caixa, com o número compartilhado
	tronco := Line{ID: "plataforma", Enabled: true, Host: "127.0.0.1", Port: pbx.port,
		User: login, Password: "s", DID: "551030000012", MaxCalls: 1, DialFormat: dialBrNacional}
	cliente := Line{ID: "inbox7", AccountID: 7, InboxID: 7, Enabled: true, Trunk: "plataforma", DID: "551030000013"}
	outro := Line{ID: "inbox8", AccountID: 8, InboxID: 8, Enabled: true, Trunk: "plataforma", DID: "551030000014"}
	// conjunto esgotado: duas empresas no número compartilhado (só fazem ligações)
	semNumero1 := Line{ID: "inbox9", AccountID: 9, InboxID: 9, Enabled: true, Trunk: "plataforma", DID: "551030000012"}
	semNumero2 := Line{ID: "inbox10", AccountID: 10, InboxID: 10, Enabled: true, Trunk: "plataforma", DID: "551030000012"}
	for _, l := range []*Line{&tronco, &cliente, &outro, &semNumero1, &semNumero2} {
		if err := l.normalize(nil); err != nil {
			t.Fatal(err)
		}
		if err := s.store.put(*l); err != nil {
			t.Fatal(err)
		}
		s.sip.applyLine(*l)
	}

	select {
	case <-pbx.registered:
	case <-time.After(5 * time.Second):
		t.Fatal("o tronco não registrou (DIGEST em maiúsculas?)")
	}
	select {
	case <-pbx.registered:
		t.Fatal("só o tronco deveria registrar")
	case <-time.After(400 * time.Millisecond):
	}
	if st, _ := s.sip.lineStatus(cliente); st.State != regRegistered {
		t.Fatalf("cliente deveria mostrar o registro do tronco: %+v", st)
	}

	sub7 := s.broker.subscribe("c7", 7)
	sub8 := s.broker.subscribe("c8", 8)

	t.Run("saída do cliente com a bina dele e formato nacional", func(t *testing.T) {
		c, err := s.sip.dial(cliente, nil, "5541999998888", "tester")
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for c.currentStatus() != statusConnected && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if c.currentStatus() != statusConnected {
			t.Fatal("a saída não conectou")
		}
		pbx.mu.Lock()
		inv, users := pbx.lastInvite, slices.Clone(pbx.authUsers)
		pbx.mu.Unlock()
		if inv.Recipient.User != "041999998888" {
			t.Errorf("destino = %q", inv.Recipient.User)
		}
		if inv.From().Address.User != "1030000013" {
			t.Errorf("bina = %q", inv.From().Address.User)
		}
		if h := inv.GetHeader("P-Asserted-Identity"); h == nil || h.Value() != "<sip:1030000013@127.0.0.1>" {
			t.Errorf("PAI = %v", h)
		}
		if !slices.Contains(users, login) {
			t.Errorf("digest deveria usar o login do tronco: %v", users)
		}
		if c.Peer != "5541999998888" || c.AccountID != 7 || c.LineID != "inbox7" {
			t.Errorf("chamada: peer=%s conta=%d linha=%s", c.Peer, c.AccountID, c.LineID)
		}

		// maxCalls=1: o outro cliente espera
		if _, err := s.sip.dial(outro, nil, "5541977776666", "tester"); !errors.Is(err, errTrunkBusy) {
			t.Errorf("deveria recusar por tronco cheio: %v", err)
		}
		c.hangup("user_ended")
		awaitEvent(t, sub7, "call-ended")
	})

	invite := func(para string) (*sipgo.DialogClientSession, error) {
		from := &sip.FromHeader{Address: sip.Uri{Scheme: "sip", User: "5541955554444", Host: "127.0.0.1"}, Params: sip.NewParams()}
		from.Params.Add("tag", generateID(8))
		to := &sip.ToHeader{Address: sip.Uri{Scheme: "sip", User: para, Host: "127.0.0.1"}}
		target := sip.Uri{Scheme: "sip", User: contactUserFor("plataforma", ""), Host: "127.0.0.1", Port: s.cfg.SIPAdvertisePort}
		return pbx.dialog.Invite(ctx, target, []byte(buildSDP("127.0.0.1", pbx.rtpPort(), ptPCMU)),
			from, to, sip.NewHeader("Content-Type", "application/sdp"))
	}

	t.Run("entrada no tronco vai para o cliente do número discado", func(t *testing.T) {
		if _, err := invite("1030000014"); err != nil {
			t.Fatal(err)
		}
		ev := awaitEvent(t, sub8, "incoming")
		if ev["sessionId"] != "inbox8" || ev["phone"] != "5541955554444" {
			t.Fatalf("incoming: %+v", ev)
		}
		for len(sub7.ch) > 0 { // sobras do teste anterior (call-list) não contam
			if data := <-sub7.ch; strings.Contains(string(data), `"incoming"`) {
				t.Fatalf("ligação vazou para o cliente 7: %s", data)
			}
		}
		// não recusa aqui: o 603 espera o ACK do PABX falso por 32 s (Timer H)
		if c := s.calls.get(ev["id"].(string)); c == nil || c.AccountID != 8 || c.InboxID != 8 {
			t.Fatalf("chamada na conta errada: %+v", c)
		}
	})

	for _, numero := range []string{"1030009999", "1030000012"} { // desconhecido e compartilhado
		t.Run("número sem dono único é recusado "+numero, func(t *testing.T) {
			d, err := invite(numero)
			if err != nil {
				t.Fatal(err)
			}
			wctx, done := context.WithTimeout(ctx, 3*time.Second)
			defer done()
			err = d.WaitAnswer(wctx, sipgo.AnswerOptions{})
			var re *sipgo.ErrDialogResponse
			if !errors.As(err, &re) || re.Res.StatusCode != 404 {
				t.Fatalf("esperava 404: %v", err)
			}
		})
	}
}
