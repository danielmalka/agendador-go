# agendador-go

Instruções para quem altera este repositório. Comportamento para o usuário: `README.md`.

## Dependências

- Adapters (`internal/scheduling/jobfile`, `process`, `trigger`, `history`) importam o domínio `internal/scheduling`; o domínio não importa adapter, framework nem logger. Só `cmd/scheduler` conhece os adapters concretos. (origem: cartão 401, 2026-12-07, Malka)
- Convenções de Go e de pastas: `.agents/skills/go-way.md` e `.agents/skills/architecture.md`. (origem: cartão 401, 2026-12-07, Malka)

## Admissão e pausa

- A decisão de executar um trigger é do service: estado e reserva do nome do job sob a mesma trava curta, solta antes de o processo rodar. A reserva é o início lógico da execução. (origem: cartão 401, 2026-12-07, Malka)
- Uma execução por nome. Trigger que perde a corrida é descartado: não há fila nem repetição. (origem: cartão 401, 2026-12-07, Malka)
- Estados: ativo ⇄ pausado; encerrando é irreversível. Repetir o estado atual não faz nada. (origem: cartão 401, 2026-12-07, Malka)
- Pausar não chama `Stop`, não cancela contexto e não acumula triggers; o que já foi admitido termina. (origem: cartão 401, 2026-12-07, Malka)
- A pausa vale só pela sessão: o serviço sobe ativo. (origem: cartão 401, 2026-12-07, Malka)
- Entrada nova se instala no cron que já existe (`Scheduler.Prepare`, depois o `install`). Nunca recrie o cron: isso deslocaria os `@every`. (origem: cartão 401, 2026-12-07, Malka)
- `scheduling.Event` leva o `Job` inteiro, com `Env`: o que guardar ou servir eventos copia só os campos de que precisa. (origem: cartão 401, 2026-12-07, Malka)

## Publicação no YAML

- Um só gravador: `jobfile.Writer`, chamado pelo service, uma mudança por vez. Ninguém mais escreve o arquivo de jobs. (origem: cartão 401, 2026-12-07, Malka)
- Ordem: conferir o arquivo, preparar o cron e o temporário, e só então `rename` e `install` com a admissão travada. Falha antes do `rename` não muda nada; depois dele, o serviço fica degradado e encerra. (origem: cartão 401, 2026-12-07, Malka)
- Nunca sobrescrever um job nem uma versão editada à mão; sem observador de arquivo. (origem: cartão 401, 2026-12-07, Malka)
- Não re-renderize a árvore YAML do arquivo existente nem serialize o job por struct: o yaml.v3 desloca comentários e corrompe textos com várias linhas. Anexe o item montado por `encodeItem`. (origem: cartão 401, 2026-12-07, Backend)
- Definição vinda de fora passa por `Loader.DecodeDefinition` ou, no mínimo, por `Job.ValidateNew`: quem cria um job executa comandos como o serviço. (origem: cartão 401, 2026-12-07, Cinza)

## Histórico

- Em memória, sem disco: todas as execuções em andamento, as 100 últimas concluídas por ordem de término, 64 KiB por fluxo; 1.000 registros de log de até 12 KiB. Reiniciar zera. (origem: cartão 401, 2026-12-07, Malka)
- Copiar do `Event` só o que é mostrado: nunca a struct `Job` nem o `env`. (origem: cartão 401, 2026-12-07, Malka)
- No observador de `cmd/scheduler`, o histórico vem antes do log, e só o primeiro fim de cada execução vale: um panic ao logar gera um segundo evento final. (origem: cartão 401, 2026-12-07, Backend)

## Comandos

- `make test` (com `-race` quando há cgo e `gcc`), `make vet`, `make test/integration`, `make cover` (mínimo 80%), `make build`, `make run`. (origem: cartão 401, 2026-12-07, Malka)
