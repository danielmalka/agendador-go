# agendador-go

Instruções para quem altera este repositório. Comportamento para o usuário: `README.md`.

## Dependências

- Adapters (`internal/scheduling/jobfile`, `process`, `trigger`) importam o domínio `internal/scheduling`; o domínio não importa adapter, framework nem logger. Só `cmd/scheduler` conhece os adapters concretos. (origem: cartão 401, 2026-12-07, Malka)
- Convenções de Go e de pastas: `.agents/skills/go-way.md` e `.agents/skills/architecture.md`. (origem: cartão 401, 2026-12-07, Malka)

## Admissão e pausa

- A decisão de executar um trigger é do service: estado e reserva do nome do job sob a mesma trava curta, solta antes de o processo rodar. A reserva é o início lógico da execução. (origem: cartão 401, 2026-12-07, Malka)
- Uma execução por nome. Trigger que perde a corrida é descartado: não há fila nem repetição. (origem: cartão 401, 2026-12-07, Malka)
- Estados: ativo ⇄ pausado; encerrando é irreversível. Repetir o estado atual não faz nada. (origem: cartão 401, 2026-12-07, Malka)
- Pausar não chama `Stop`, não cancela contexto e não acumula triggers; o que já foi admitido termina. (origem: cartão 401, 2026-12-07, Malka)
- A pausa vale só pela sessão: o serviço sobe ativo. (origem: cartão 401, 2026-12-07, Malka)
- Entrada nova se instala no cron que já existe (`Scheduler.Prepare`, depois o `install`). Nunca recrie o cron: isso deslocaria os `@every`. (origem: cartão 401, 2026-12-07, Malka)
- `scheduling.Event` leva o `Job` inteiro, com `Env`: o que guardar ou servir eventos copia só os campos de que precisa. (origem: cartão 401, 2026-12-07, Malka)

## Comandos

- `make test` (com `-race` quando há cgo e `gcc`), `make vet`, `make test/integration`, `make cover` (mínimo 80%), `make build`, `make run`. (origem: cartão 401, 2026-12-07, Malka)
