package main

import (
	"errors"
	"strings"
)

// Tronco compartilhado: uma linha-tronco registra na operadora (uma conta só) e as
// linhas de cliente (`trunk` = id do tronco) andam nela sem registrar. Cada cliente
// sai com o próprio número (`did`) como bina e recebe as ligações discadas para ele;
// sem `did`, sai por um número do conjunto do tronco (`dids`, rodizio.go) e não recebe.
// Caso de uso: Agil Telecom, uma conta SIP da Gaussgate com um pool de números.

const (
	dialE164       = "e164"        // manda os dígitos como chegam (padrão)
	dialBrNacional = "br_nacional" // 55AA9NNNNNNNN -> 0AA9NNNNNNNN; bina sem o 55
)

var (
	errTrunkBusy = errors.New("trunk_busy: todas as linhas do tronco estão ocupadas")
	errLineBusy  = errors.New("line_busy: a empresa chegou ao limite de ligações ao mesmo tempo")
)

func digitsOnly(v string) string {
	var b strings.Builder
	for _, r := range v {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// semPais tira o 55 de um número brasileiro completo (DDD + 8/9 dígitos).
func semPais(d string) string {
	if strings.HasPrefix(d, "55") && (len(d) == 12 || len(d) == 13) {
		return d[2:]
	}
	return d
}

// sameNumber compara só os dígitos, com ou sem o 55 do Brasil.
func sameNumber(a, b string) bool {
	da, db := digitsOnly(a), digitsOnly(b)
	return da != "" && db != "" && semPais(da) == semPais(db)
}

// formatDial aplica o formato de discagem da operadora ao número de destino.
// br_nacional: sempre 0 + DDD + número (exigência da Agil). Número local (8/9
// dígitos) ganha o DDD do próprio DID da linha; sem DID, passa como está.
func formatDial(phone, format, did string) string {
	if format != dialBrNacional {
		return phone
	}
	d := digitsOnly(phone)
	if d != phone || strings.HasPrefix(d, "0") { // * ou # (serviço) ou já tem o 0
		return phone
	}
	n := semPais(d)
	switch len(n) {
	case 10, 11:
		return "0" + n
	case 8, 9:
		if ddd := semPais(digitsOnly(did)); len(ddd) >= 10 {
			return "0" + ddd[:2] + n
		}
	}
	return phone
}

// callerID é o número que vai no From da linha de cliente.
func callerID(did, format string) string {
	d := digitsOnly(did)
	if format == dialBrNacional {
		return semPais(d)
	}
	return d
}

// effective devolve a linha pronta para discar/confiar: numa linha de cliente, os
// dados de conexão (servidor, login, senha, formato) vêm do tronco. Tronco ausente
// ou desligado = linha sem servidor (a discagem recusa com mensagem clara).
func (s *server) effective(l Line) Line {
	if l.Trunk == "" {
		return l
	}
	t, ok := s.store.get(l.Trunk)
	if !ok || !t.Enabled || t.Trunk != "" { // tronco de tronco não vale
		l.Host = ""
		return l
	}
	l.Mode = modeRegisterOut
	l.Host, l.Port, l.Transport, l.Proxy = t.Host, t.Port, t.Transport, t.Proxy
	l.User, l.AuthUser, l.Password = t.User, t.AuthUser, t.Password
	if l.DialFormat == "" {
		l.DialFormat = t.DialFormat
	}
	if l.DID == "" {
		l.DIDs = t.DIDs // sem número fixo: rodízio entre os números do tronco
	}
	return l
}

// trunkOf: id do tronco que limita a linha (ela mesma, se for um tronco ou avulsa).
func trunkOf(l Line) string {
	if l.Trunk != "" {
		return l.Trunk
	}
	return l.ID
}

// trunkBusy: o tronco chegou ao maxCalls, somando as ligações dele e dos clientes.
func (s *server) trunkBusy(l Line) bool {
	t, ok := s.store.get(trunkOf(l))
	if !ok || t.MaxCalls <= 0 {
		return false
	}
	return s.trunkActive(t.ID) >= t.MaxCalls
}

// lineBusy: a linha de cliente chegou ao próprio maxCalls (teto da empresa). Vale
// para toda ligação de saída dela, inclusive a discagem manual do navegador.
func (s *server) lineBusy(l Line) bool {
	return l.Trunk != "" && l.MaxCalls > 0 && s.calls.countForLine(l.ID) >= l.MaxCalls
}

func (s *server) trunkActive(trunkID string) int {
	ids := map[string]bool{trunkID: true}
	for _, l := range s.store.all() {
		if l.Trunk == trunkID {
			ids[l.ID] = true
		}
	}
	s.calls.mu.RLock()
	defer s.calls.mu.RUnlock()
	n := 0
	for _, c := range s.calls.byID {
		if ids[c.LineID] {
			n++
		}
	}
	return n
}

// childByDID: a linha de cliente do tronco cujo número é um dos discados. Número
// usado por mais de um cliente (o compartilhado, quando o conjunto acaba) não é de
// ninguém: found=false. hasChildren diz se o tronco tem clientes.
func (s *server) childByDID(trunkID string, numbers ...string) (child Line, found, hasChildren bool) {
	achados := 0
	for _, l := range s.store.all() {
		if l.Trunk != trunkID || !l.Enabled {
			continue
		}
		hasChildren = true
		for _, n := range numbers {
			if l.DID != "" && sameNumber(n, l.DID) {
				child, achados = l, achados+1
				break
			}
		}
	}
	if achados != 1 {
		return Line{}, false, hasChildren
	}
	return child, true, true
}

// pickOnTrunk: ligação que chegou pela linha t. Se t é tronco com clientes, vai para
// o dono do número discado; sem dono, fica no tronco só se ele tiver caixa.
func (s *server) pickOnTrunk(t Line, numbers ...string) (Line, bool) {
	child, found, has := s.childByDID(t.ID, numbers...)
	if found {
		return child, true
	}
	if has && t.InboxID == 0 {
		return Line{}, false
	}
	return t, true
}
