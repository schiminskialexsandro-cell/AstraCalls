package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
)

// Números fictícios (DDD 10 não existe): o repositório é público.
var didsTeste = []string{"551030000021", "551030000022", "551030000023"}

func rodizioDeTeste(agora *time.Time) *rotation {
	r := newRotation()
	r.now = func() time.Time { return *agora }
	r.intn = func(int) int { return 0 } // empate: o primeiro, para o teste ser previsível
	return r
}

func TestRodizioEquilibrado(t *testing.T) {
	agora := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	r := rodizioDeTeste(&agora)
	usos := map[string]int{}
	for i := range 30 {
		usos[r.pickCallerID("plataforma", didsTeste, fmt.Sprintf("55109000%05d", i))]++
	}
	for _, d := range didsTeste {
		if usos[d] != 10 {
			t.Fatalf("rodízio desequilibrado: %v", usos)
		}
	}
	// ligações de mais de uma hora não contam mais
	agora = agora.Add(rodizioJanela)
	r.pickCallerID("plataforma", didsTeste[:1], "5510911110000")
	if got := r.pickCallerID("plataforma", didsTeste, "5510911110001"); got != didsTeste[1] {
		t.Errorf("depois de uma hora, o menos usado é o segundo: %s", got)
	}
	// os números são contados por tronco
	if got := r.pickCallerID("outro", didsTeste, "5510911110002"); got != didsTeste[0] {
		t.Errorf("tronco novo começa do zero: %s", got)
	}
}

func TestRodizioMesmoContato(t *testing.T) {
	agora := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	r := rodizioDeTeste(&agora)
	primeiro := r.pickCallerID("plataforma", didsTeste, "+55 10 98888-7777")
	for i := range 5 {
		r.pickCallerID("plataforma", didsTeste, fmt.Sprintf("5510922220%03d", i))
	}
	// com ou sem o 55, mesmo contato, mesmo número (mesmo sendo o mais usado)
	if got := r.pickCallerID("plataforma", didsTeste, "10988887777"); got != primeiro {
		t.Errorf("mesmo contato deveria repetir %s, veio %s", primeiro, got)
	}
	// número que saiu do conjunto não vale mais
	semPrimeiro := slices.DeleteFunc(slices.Clone(didsTeste), func(d string) bool { return d == primeiro })
	if got := r.pickCallerID("plataforma", semPrimeiro, "5510988887777"); got == primeiro {
		t.Error("número fora do conjunto não pode ser usado")
	}
	// depois de 7 dias sem ligar, volta ao menos usado
	agora = agora.Add(rodizioContato)
	r.pickCallerID("plataforma", didsTeste[1:], "5510933330000") // didsTeste[0] fica com menos uso
	if got := r.pickCallerID("plataforma", didsTeste, "5510977776666"); got != didsTeste[0] {
		t.Errorf("contato novo vai para o menos usado: %s", got)
	}
}

func TestRodizioPausaPorFalhas(t *testing.T) {
	agora := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	r := rodizioDeTeste(&agora)
	d := didsTeste[0]
	// ocupado, não atendeu, cancelado e sem resposta não contam; atendida zera
	for _, code := range []int{503, 503, 503, 503, 486, 503, 480, 404, 487, 403, 0, 600, 200} {
		r.result("plataforma", d, code)
	}
	if r.pickCallerID("plataforma", didsTeste, "5510944440000") != d {
		t.Fatal("sem 5 falhas seguidas o número continua no rodízio")
	}
	for _, code := range []int{403, 404, 500, 503, 604} {
		r.result("plataforma", d, code)
	}
	st := r.status("plataforma", didsTeste)
	if st[0]["paused"] != true || st[1]["paused"] != false {
		t.Fatalf("status: %v", st)
	}
	for i := range 20 {
		if got := r.pickCallerID("plataforma", didsTeste, fmt.Sprintf("5510955550%03d", i)); got == d {
			t.Fatal("número pausado não pode sair")
		}
	}
	// contato que usava o número pausado vai para outro
	if got := r.pickCallerID("plataforma", didsTeste, "5510944440000"); got == d {
		t.Error("mesmo contato não vale com o número pausado")
	}
	agora = agora.Add(rodizioPausa)
	if st := r.status("plataforma", didsTeste); st[0]["paused"] != false {
		t.Errorf("a pausa acaba em 30 minutos: %v", st[0])
	}
}

func TestRodizioTodosPausados(t *testing.T) {
	agora := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	r := rodizioDeTeste(&agora)
	for _, d := range didsTeste {
		for range rodizioFalhas {
			r.result("plataforma", d, 503)
		}
	}
	usos := map[string]int{}
	for i := range 6 {
		usos[r.pickCallerID("plataforma", didsTeste, fmt.Sprintf("5510966660%03d", i))]++
	}
	if len(usos) != 3 || usos[""] != 0 {
		t.Errorf("com todos pausados, usa todos: %v", usos)
	}
	if r.pickCallerID("plataforma", nil, "5510966660000") != "" {
		t.Error("conjunto vazio não tem número")
	}
}

func TestRodizioConcorrente(t *testing.T) {
	r := newRotation()
	var wg sync.WaitGroup
	var mu sync.Mutex
	usos := map[string]int{}
	for i := range 300 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := r.pickCallerID("plataforma", didsTeste, fmt.Sprintf("55109777%05d", i))
			r.result("plataforma", d, 486)
			mu.Lock()
			usos[d]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	for _, d := range didsTeste {
		if usos[d] != 100 {
			t.Fatalf("ligações simultâneas desequilibraram o rodízio: %v", usos)
		}
	}
}

func TestRodizioValidaDIDs(t *testing.T) {
	tronco := Line{ID: "plataforma", Enabled: true, Host: "h", User: "u",
		DIDs: []string{"+55 (10) 3000-0021", "551030000022"}}
	if err := tronco.normalize(nil); err != nil || !slices.Equal(tronco.DIDs, didsTeste[:2]) {
		t.Fatalf("dids normalizados: %v %v", tronco.DIDs, err)
	}
	ruins := map[string][]string{
		"repetido com e sem 55": {"551030000021", "1030000021"},
		"curto":                 {"3000"},
		"vazio":                 {"(  )"},
	}
	for nome, dids := range ruins {
		l := Line{ID: "plataforma", Enabled: true, Host: "h", User: "u", DIDs: dids}
		if l.normalize(nil) == nil {
			t.Errorf("%s deveria falhar", nome)
		}
	}
	cliente := Line{ID: "inbox7", AccountID: 7, Trunk: "plataforma", DIDs: didsTeste}
	if cliente.normalize(nil) == nil {
		t.Error("linha de cliente não tem conjunto próprio")
	}
	if got := tronco.public()["dids"]; !slices.Equal(got.([]string), didsTeste[:2]) {
		t.Errorf("public: %v", got)
	}
}

// De ponta a ponta: a linha de cliente sem did sai por um número do conjunto do
// tronco; com did fixo, sai pelo dela. Recusas da operadora tiram o número.
func TestRodizioEndToEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pbx := startFakePBX(t, ctx)
	login := "1030000020_EXEMPLO"
	pbx.creds = map[string][2]string{login: {login, "s"}}
	for _, d := range didsTeste {
		pbx.creds[callerID(d, dialBrNacional)] = [2]string{login, "s"}
	}
	pbx.creds["1030000099"] = [2]string{login, "s"}
	s := startConnector(t, ctx)

	tronco := Line{ID: "plataforma", Enabled: true, Host: "127.0.0.1", Port: pbx.port,
		User: login, Password: "s", DIDs: didsTeste[:2], DialFormat: dialBrNacional}
	rodizio := Line{ID: "inbox7", AccountID: 7, InboxID: 7, Enabled: true, Trunk: "plataforma"}
	fixo := Line{ID: "inbox8", AccountID: 8, InboxID: 8, Enabled: true, Trunk: "plataforma", DID: "551030000099"}
	for _, l := range []*Line{&tronco, &rodizio, &fixo} {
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
		t.Fatal("o tronco não registrou")
	}
	sub7 := s.broker.subscribe("c7", 7)
	sub8 := s.broker.subscribe("c8", 8)

	ligar := func(l Line, phone string, sub *subscriber) (bina string, c *Call) {
		t.Helper()
		c, err := s.sip.dial(l, nil, phone, "tester")
		if err != nil {
			t.Fatal(err)
		}
		ev := awaitEvent(t, sub, "call-ended")
		if ev["callerId"] != c.CallerID {
			t.Errorf("call-ended sem a bina: %v", ev["callerId"])
		}
		pbx.mu.Lock()
		bina = pbx.lastInvite.From().Address.User
		pbx.mu.Unlock()
		return bina, c
	}
	recusar := func(code int) {
		pbx.mu.Lock()
		pbx.rejectCode = code
		pbx.mu.Unlock()
	}
	recusar(503)

	t.Run("cliente sem did sai por um número do conjunto e devolve a bina", func(t *testing.T) {
		bina, c := ligar(rodizio, "5510988887777", sub7)
		if bina != callerID(c.CallerID, dialBrNacional) || !slices.Contains(didsTeste[:2], c.CallerID) {
			t.Fatalf("bina %s, callerId %s", bina, c.CallerID)
		}
	})

	t.Run("cliente com did fixo não entra no rodízio", func(t *testing.T) {
		for range rodizioFalhas {
			if bina, c := ligar(fixo, "5510977776666", sub8); bina != "1030000099" || c.CallerID != "551030000099" {
				t.Fatalf("bina %s, callerId %s", bina, c.CallerID)
			}
		}
		if st := s.rodizio().status("plataforma", []string{"551030000099"}); st[0]["callsLastHour"] != 0 {
			t.Errorf("did fixo não conta no rodízio: %v", st)
		}
	})

	t.Run("5 recusas seguidas tiram o número e o status mostra", func(t *testing.T) {
		// mesmo contato: as próximas 4 saem pelo mesmo número da primeira
		_, primeira := ligar(rodizio, "5510988887777", sub7) // 2ª
		for range 3 {
			ligar(rodizio, "5510988887777", sub7)
		}
		recusar(0)
		c, err := s.sip.dial(rodizio, nil, "5510988887777", "tester")
		if err != nil {
			t.Fatal(err)
		}
		if c.CallerID == primeira.CallerID {
			t.Errorf("número pausado continuou saindo: %s", c.CallerID)
		}
		c.hangup("user_ended")
		awaitEvent(t, sub7, "call-ended")

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/lines/plataforma/status", nil)
		req.SetPathValue("id", "plataforma")
		s.handleLineStatus(rec, req)
		var body struct {
			Numbers []struct {
				DID           string `json:"did"`
				CallsLastHour int    `json:"callsLastHour"`
				Paused        bool   `json:"paused"`
			} `json:"numbers"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Numbers) != 2 {
			t.Fatalf("status: %s", rec.Body.String())
		}
		for _, n := range body.Numbers {
			if n.Paused != (n.DID == primeira.CallerID) {
				t.Errorf("pausa errada: %+v", n)
			}
			if n.DID == primeira.CallerID && n.CallsLastHour != 5 {
				t.Errorf("ligações na última hora: %+v", n)
			}
		}
	})

	// br_nacional: destino local (8/9 dígitos) ganha 0 + DDD do número que o rodízio
	// escolheu, então a escolha precisa vir antes de formatar o destino.
	t.Run("destino local sai com 0 + DDD do número escolhido", func(t *testing.T) {
		recusar(503)
		for _, local := range []string{"988881111", "38882222"} {
			_, c := ligar(rodizio, local, sub7)
			pbx.mu.Lock()
			destino := pbx.lastInvite.Recipient.User
			pbx.mu.Unlock()
			if want := "0" + callerID(c.CallerID, dialBrNacional)[:2] + local; destino != want {
				t.Errorf("destino %q pela bina %s, quer %q", destino, c.CallerID, want)
			}
		}
	})
}

// O maxCalls da linha de cliente é o teto da empresa: a ligação a mais é recusada
// antes de sair, e uma empresa no teto não trava a outra.
func TestLinhaClienteNoTeto(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := startConnector(t, ctx)
	tronco := Line{ID: "plataforma", Enabled: true, Host: "127.0.0.1", Port: 5060, User: "1030000020_EXEMPLO",
		DIDs: didsTeste[:2], MaxCalls: 30}
	cheia := Line{ID: "inbox9", AccountID: 9, InboxID: 9, Enabled: true, Trunk: "plataforma", MaxCalls: 1}
	livre := Line{ID: "inbox10", AccountID: 10, InboxID: 10, Enabled: true, Trunk: "plataforma", MaxCalls: 1}
	for _, l := range []*Line{&tronco, &cheia, &livre} {
		if err := l.normalize(nil); err != nil {
			t.Fatal(err)
		}
		if err := s.store.put(*l); err != nil {
			t.Fatal(err)
		}
	}
	s.calls.mu.Lock()
	s.calls.byID["em-curso"] = &Call{ID: "em-curso", LineID: "inbox9"}
	s.calls.mu.Unlock()
	defer func() {
		s.calls.mu.Lock()
		delete(s.calls.byID, "em-curso")
		s.calls.mu.Unlock()
	}()

	if _, err := s.sip.dial(cheia, nil, "5510988887777", "tester"); !errors.Is(err, errLineBusy) {
		t.Fatalf("esperava line_busy, veio %v", err)
	}
	if !s.lineBusy(cheia) || s.lineBusy(livre) || s.lineBusy(tronco) {
		t.Fatal("teto aplicado na linha errada")
	}
}
