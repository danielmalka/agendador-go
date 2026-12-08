# agendador-go

Instruções para quem altera este repositório. Comportamento para o usuário: `README.md`.

## Dependências

- Adapters (`internal/scheduling/jobfile`, `process`, `trigger`, `history`, `internal/http/server`) importam o domínio `internal/scheduling`; o domínio não importa adapter, framework nem logger. Só `cmd/scheduler` monta os adapters concretos; o `server` recebe por interface o que usa e importa só os tipos de `history`. (origem: cartão 401, 2026-12-07, Malka)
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

## API local

- Um contrato só, `/api/v1`, para a tela e para o agente; ninguém grava o YAML por outro caminho. A tabela de operações e erros está no README. (origem: cartão 401, 2026-12-07, Malka)
- Porta padrão 8899; `-web-port 0` é o modo antigo, idêntico: sem porta, sem trava do arquivo, sem histórico. (origem: cartão 401, 2026-12-07, Malka)
- Fronteira de confiança: só `127.0.0.1`; todo caminho passa por `guard` (Host exato, cabeçalhos); toda rota que altera passa por `change` (Origin, `X-Local-Request`, JSON, 64 KiB); nenhuma ação em `GET`; sem CORS. Rota ou arquivo estático novo entra dentro disso. (origem: cartão 401, 2026-12-07, Malka)
- Resposta de erro é texto fixo de `problem.go`; nunca `err.Error()`. (origem: cartão 401, 2026-12-07, Cinza)
- Encerramento: `CloseAdmission` primeiro (espera um commit em andamento), depois `Stop` e o fechamento HTTP em paralelo no mesmo prazo. (origem: cartão 401, 2026-12-07, Malka)
- `POST /api/v1/shutdown` entra nesse mesmo caminho, depois de enviar o `202`; o primeiro sinal que chegar em seguida vale como segundo e corta a espera. (origem: cartão 401, 2026-12-08, Cinza)
- Teste nunca usa a porta 8899: passe `-web-port 0` ou uma porta livre. (origem: cartão 401, 2026-12-07, Backend)

## Interface web

- A tela é embutida no binário (`internal/http/server/ui`, `go:embed`) e servida na raiz atrás do mesmo `guard`: sem build de frontend, sem CDN e sem dependência nova. (origem: cartão 401, 2026-12-08, Malka)
- A CSP é `default-src 'self'`: nada de script ou estilo inline. O JS monta a tela com `createElement` e `textContent`; nome de job e saída nunca passam por `innerHTML`. (origem: cartão 401, 2026-12-08, Malka)
- A tela fala só `/api/v1` e não grava o YAML por outro caminho. Polling: no máximo uma consulta por tela visível a cada 2 s. (origem: cartão 401, 2026-12-08, Malka)
- O Desligar da tela usa `POST /api/v1/shutdown`, o mesmo caminho do primeiro sinal; depois do `202` ou de um `503 stopping` a tela entra num estado final, para o polling e não faz requisição nova. (origem: cartão 401, 2026-12-08, Malka)
- O aceite da tela é `integration_suite/ui_flow_test.go`, com Chromium headless; sem Playwright o teste é pulado, nunca aprovado sem navegador. (origem: cartão 401, 2026-12-08, Frontend)

## Decisões

- Uso local na máquina do dono, sem senha nem login: não adicione autenticação, e o agendador não recusa nem avisa quando roda como `root`. O risco (qualquer usuário local cria jobs com os privilégios do serviço) fica documentado no README. (origem: cartão 401, 2026-12-07, Malka)
- Arquivo de jobs que não pode ser substituído (somente leitura, montagem `:ro`, link simbólico, hard link, ACL, diretório gravável por outros) não impede a subida: só a criação fica desligada (`writable:false`, `503 config_not_writable`), com o motivo no log sem caminho. Com `-web-port 0`, nada muda. (origem: cartão 401, 2026-12-07, Malka)
- A tela terá um botão "Desligar", com confirmação, que faz o mesmo que o primeiro Ctrl+C, pela operação `POST /api/v1/shutdown`, aberta também a agentes locais. (origem: cartão 401, 2026-12-08, Malka)

## Comandos

- `make test` (com `-race` quando há cgo e `gcc`), `make vet`, `make lint` (golangci-lint v2, config em `.golangci.yml`), `make test/integration`, `make cover` (mínimo 80%), `make build`, `make run`. (origem: cartão 401, 2026-12-07, Malka)
