package main

import (
	"math/rand/v2"
	"sync"
	"time"
)

// Rodízio de bina no tronco: a linha de cliente sem `did` sai, a cada ligação, por um
// dos números do tronco (`dids`). Só existe saída: ninguém recebe por esses números.
// A escolha fica aqui porque o conector vê as ligações de todos os servidores que
// usam o mesmo tronco. Tudo em memória: um restart zera as contagens (aceitável).
const (
	rodizioJanela      = time.Hour          // "menos usado" conta as ligações desta janela
	rodizioContato     = 7 * 24 * time.Hour // o mesmo contato vê o mesmo número por até 7 dias
	rodizioFalhas      = 5                  // falhas seguidas da operadora que tiram o número
	rodizioPausa       = 30 * time.Minute   // tempo fora do rodízio
	rodizioLimpezaCada = time.Hour
)

type rodizioContatoUso struct {
	did string
	em  time.Time
}

type rotation struct {
	mu      sync.Mutex
	now     func() time.Time
	intn    func(int) int
	usos    map[string][]time.Time       // tronco|número -> inícios na última hora
	contato map[string]rodizioContatoUso // tronco|contato -> último número usado
	falhas  map[string]int               // tronco|número -> falhas seguidas
	pausa   map[string]time.Time         // tronco|número -> fora do rodízio até
	limpeza time.Time
}

func newRotation() *rotation {
	return &rotation{
		now: time.Now, intn: rand.IntN,
		usos: map[string][]time.Time{}, contato: map[string]rodizioContatoUso{},
		falhas: map[string]int{}, pausa: map[string]time.Time{},
	}
}

func (s *server) rodizio() *rotation {
	s.rotOnce.Do(func() {
		if s.rot == nil {
			s.rot = newRotation()
		}
	})
	return s.rot
}

func rodizioChave(trunkID, v string) string { return trunkID + "|" + v }

// usosRecentes descarta o que saiu da janela e devolve quantos sobraram. Com o mu.
func (r *rotation) usosRecentes(chave string, agora time.Time) int {
	v := r.usos[chave]
	i := 0
	for i < len(v) && agora.Sub(v[i]) >= rodizioJanela {
		i++
	}
	if i == len(v) {
		delete(r.usos, chave)
		return 0
	}
	if i > 0 {
		r.usos[chave] = v[i:]
	}
	return len(v) - i
}

func (r *rotation) pausado(chave string, agora time.Time) bool {
	ate, ok := r.pausa[chave]
	if ok && !agora.Before(ate) {
		delete(r.pausa, chave)
		return false
	}
	return ok
}

// limpar tira os contatos vencidos e os números sem uso, para a memória não crescer. Com o mu.
func (r *rotation) limpar(agora time.Time) {
	if agora.Sub(r.limpeza) < rodizioLimpezaCada {
		return
	}
	r.limpeza = agora
	for k, u := range r.contato {
		if agora.Sub(u.em) >= rodizioContato {
			delete(r.contato, k)
		}
	}
	for k := range r.usos {
		r.usosRecentes(k, agora)
	}
	for k := range r.pausa {
		r.pausado(k, agora)
	}
}

// pickCallerID escolhe o número de saída para ligar para `contact`:
//  1. o mesmo dos últimos 7 dias com esse contato, se ainda está no conjunto e ativo;
//  2. senão, o com menos ligações iniciadas na última hora (todas as linhas do
//     tronco); empate, aleatório.
//
// Número pausado por falhas fica de fora; se todos estão pausados, valem todos.
// Conta a ligação como iniciada. Conjunto vazio devolve "".
func (r *rotation) pickCallerID(trunkID string, dids []string, contact string) string {
	if len(dids) == 0 {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	agora := r.now()
	r.limpar(agora)

	ativos := make([]string, 0, len(dids))
	for _, d := range dids {
		if !r.pausado(rodizioChave(trunkID, d), agora) {
			ativos = append(ativos, d)
		}
	}
	if len(ativos) == 0 {
		ativos = dids
	}

	chaveContato := ""
	if c := semPais(digitsOnly(contact)); c != "" {
		chaveContato = rodizioChave(trunkID, c)
	}
	escolhido := ""
	if u, ok := r.contato[chaveContato]; ok && chaveContato != "" && agora.Sub(u.em) < rodizioContato {
		for _, d := range ativos {
			if d == u.did {
				escolhido = d
				break
			}
		}
	}
	if escolhido == "" {
		menor, empatados := -1, []string{}
		for _, d := range ativos {
			n := r.usosRecentes(rodizioChave(trunkID, d), agora)
			switch {
			case menor < 0 || n < menor:
				menor, empatados = n, []string{d}
			case n == menor:
				empatados = append(empatados, d)
			}
		}
		escolhido = empatados[r.intn(len(empatados))]
	}

	k := rodizioChave(trunkID, escolhido)
	r.usos[k] = append(r.usos[k], agora)
	if chaveContato != "" {
		r.contato[chaveContato] = rodizioContatoUso{did: escolhido, em: agora}
	}
	return escolhido
}

// falhaDaOperadora: recusa que indica problema com o número de saída. Ocupado (486,
// 600), não atendeu (480, 408) e cancelado (487) não contam.
func falhaDaOperadora(code int) bool {
	return code == 403 || code == 404 || (code >= 500 && code < 600) || (code > 600 && code < 700)
}

// result registra como terminou a tentativa pelo número `did`. code = resposta final
// SIP (200 = atendida); 0 = sem resposta da operadora (não muda nada). Qualquer outra
// resposta zera a sequência, porque a operadora aceitou a bina.
func (r *rotation) result(trunkID, did string, code int) {
	if did == "" || code == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k := rodizioChave(trunkID, did)
	if !falhaDaOperadora(code) {
		delete(r.falhas, k)
		return
	}
	r.falhas[k]++
	if r.falhas[k] >= rodizioFalhas {
		delete(r.falhas, k)
		r.pausa[k] = r.now().Add(rodizioPausa)
	}
}

// status por número: ligações na última hora e se está fora do rodízio (e até quando).
func (r *rotation) status(trunkID string, dids []string) []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	agora := r.now()
	out := make([]map[string]any, 0, len(dids))
	for _, d := range dids {
		k := rodizioChave(trunkID, d)
		item := map[string]any{
			"did": d, "callsLastHour": r.usosRecentes(k, agora),
			"paused": r.pausado(k, agora), "failures": r.falhas[k],
		}
		if item["paused"] == true {
			item["pausedUntil"] = r.pausa[k].UnixMilli()
		}
		out = append(out, item)
	}
	return out
}
