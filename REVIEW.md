# Guia de revisão

## Como usar

Este arquivo diz ao revisor o que procurar neste projeto. O dono o preenche. O revisor o lê primeiro e liga cada achado a uma regra abaixo, ou diz que nenhuma regra se aplica. Mantenha poucas entradas e concretas. A revisão lê este arquivo da branch base, então uma mudança nele para o merge e vai ao dono.

## Regras

Uma entrada por área. Cada uma traz as perguntas de revisão e os testes de aceite que a provam. Os nomes vêm do `AGENTS.md` e foram conferidos no código.

### API HTTP local e tela embutida

- Sintoma: rota nova que não passa por `guard`; alteração sem `s.change(...)`; ação em `GET`; erro devolvido com `err.Error()` em vez de um `problem*` fixo; arquivo novo em `ui/` com script inline, CDN ou `innerHTML`; texto de job ou de saída fora de `textContent`.
- Por que importa: `guard` e `change` são as defesas de Host exato, cabeçalho local e CSP; quebrá-las abre a API a páginas externas (CSRF, rebinding) e a XSS.
- Exemplo: `internal/http/server/guard.go:22` (`guard`), `internal/http/server/guard.go:50` (`change`)
- Teste de aceite: `go test ./internal/http/server/...` (`guard_test.go`, `ui_test.go`, `server_test.go`, `shutdown_test.go`, `lifecycle_test.go`); `integration_suite/ui_flow_test.go` (Chromium headless; pula sem Playwright).

### Gravação do arquivo de jobs (YAML)

- Sintoma: re-renderização da árvore YAML ou serialização de struct em vez de anexar o item de `encodeItem`; campo novo em `Job` que não entrou em `encodeItem`; outro código que escreve o arquivo; falha depois do rename que não vira `ErrCommitUncertain`.
- Por que importa: o arquivo é do operador e tem comentários; `Equivalent` recusa o `extend` quando `encodeItem` não cobre um campo, e uma publicação incerta precisa ser visível.
- Exemplo: `internal/scheduling/jobfile/writer.go:224` (`encodeItem`), `internal/scheduling/definition.go:87` (`Equivalent`)
- Teste de aceite: `go test ./internal/scheduling/jobfile/...`; `integration_suite/publication_flow_test.go`, `integration_suite/creation_off_flow_test.go`.

### Execução de processos

- Sintoma: shell ou concatenação de texto em `Argv`; variável de ambiente nova fora de `cmd.Env` ou presente em log ou histórico; perda de `Setpgid` ou do kill dos descendentes.
- Por que importa: é a superfície de execução de comandos; um job não pode virar injeção nem deixar processos órfãos.
- Exemplo: `internal/scheduling/process/runner.go`, `internal/scheduling/process/runner_unix.go`
- Teste de aceite: `go test ./internal/scheduling/process/...` (`runner_test.go`, `runner_unix_test.go`).

### Admissão, pausa e encerramento

- Sintoma: estado e reserva fora da mesma trava; pausa que usa `Stop` ou cancela execução; entrada nova sem `Prepare` + install (recria o cron e desloca `@every`); `CloseAdmission` depois de `Stop` ou `Shutdown`.
- Por que importa: a ordem decide se um job em andamento termina e se o desligamento é gracioso, no primeiro sinal ou por `POST /api/v1/shutdown`.
- Exemplo: `internal/scheduling/service.go:91` (`CloseAdmission`), `cmd/scheduler/web.go` (`serve`)
- Teste de aceite: `go test ./internal/scheduling/ ./cmd/scheduler/...`; `integration_suite/shutdown_flow_test.go`, `integration_suite/web_flow_test.go`.

### Histórico e log

- Sintoma: cópia de `Job` ou `Env` do evento para o histórico; limite novo acima dos tetos (`MaxEndedRuns`, `MaxStreamBytes`, `MaxLogEntries`, `MaxLogEntryBytes`, `MaxPageSize`); no observador, log antes do histórico.
- Por que importa: segredos de `Env` não podem vazar pela API e a memória é limitada.
- Exemplo: `internal/scheduling/history/store.go`, `internal/http/server/history.go`
- Teste de aceite: `go test ./internal/scheduling/history/... ./internal/http/server/...`; `cmd/scheduler/history_test.go`.

### Definição externa e configuração

- Sintoma: entrada de fora que não passa por `Loader.DecodeDefinition` e `Job.ValidateNew`; campo novo sem validação nem mensagem em `fieldMessages`; teste que usa a porta 8899; `-web-port 0` que deixa de ser idêntico ao modo sem API.
- Por que importa: é a fronteira de confiança dos dados; a 8899 é a porta do operador e colide com o serviço real.
- Exemplo: `internal/http/server/problem.go:49` (`fieldMessages`), `internal/scheduling/jobfile/loader.go`
- Teste de aceite: `go test ./config/... ./internal/scheduling/jobfile/...`; `make test`, `make vet` e `make lint` sem avisos.

## Ignorar

Uma entrada por padrão que é ruído. Cada entrada diz "ignore este padrão neste tipo de arquivo". Um achado que casa com uma entrada é reportado como ignorado por regra e não gasta uma rodada.

- Ignorar qualquer achado em `internal/scheduling/mock/mock.go` (dublê de teste).
- Ignorar estilo em `*_test.go` fora do foco do aceite.
- Ignorar `scripts/hello.py` (demo) e `scripts/ui_e2e.cjs` (harness de teste, fora do binário).
- Ignorar `internal/http/server/ui/favicon.svg` e `internal/http/server/ui/styles.css`.
- Ignorar os stubs `runner_other.go`, `writer_other.go` e `writer_acl_other.go`, salvo para conferir o modo seguro.
- Ignorar `go.sum`, `bin/` e `coverage.out`.
- Ignorar texto pt-BR em `internal/http/server/problem.go` e `internal/http/server/ui/` apontado como erro de ortografia: é intencional.

## Caminhos críticos

Globs de caminho no estilo `.gitignore`. Um pull request que toca um caminho que casa para antes do merge, e o dono decide. Deixe a lista vazia para não ter parada. Cada entrada é um glob entre crases; o texto depois dele é o motivo, não faz parte do glob.

- `internal/http/server/*.go` fronteira HTTP: `guard`, `change`, `problem.go`, rotas e estáticos
- `internal/http/server/ui/**` tela embutida sob CSP, sem `innerHTML`
- `internal/scheduling/jobfile/**` gravação do YAML do operador, trava e substituição atômica
- `internal/scheduling/publication.go` publicação de jobs e `ErrCommitUncertain`
- `internal/scheduling/service.go` admissão, pausa e `CloseAdmission`
- `internal/scheduling/process/**` execução de comandos, grupos de processos e ambiente
- `internal/scheduling/history/**` histórico e log expostos pela API, com tetos
- `internal/scheduling/definition.go` validação de definição vinda de fora
- `cmd/scheduler/main.go` sinais e escalonamento do encerramento
- `cmd/scheduler/web.go` listener `tcp4` em `127.0.0.1` e ordem do encerramento
- `config/config.go` flags e padrões (`-web-port`)
- `.golangci.yml` regras do lint e exclusões
