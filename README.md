# agendador-go

Agendador de tarefas em Go. Lê um arquivo YAML com a lista de jobs e executa cada um conforme sua expressão cron: scripts Python, CLIs ou qualquer executável com argumentos de linha de comando.

- Um único binário, sem banco de dados. Por padrão ele também abre uma [API local](#api-local) em `127.0.0.1:8899` para criar jobs, pausar, consultar execuções e desligar o serviço, com uma [tela web](#interface-web) em `http://127.0.0.1:8899/`; `-web-port 0` desliga a API e a tela.
- Os comandos são executados diretamente via `os/exec`, **nunca por um shell**.
- Cada job roda em seu próprio *process group* (Unix), então um timeout ou um shutdown mata também os processos filhos e netos.
- Se uma execução ainda está em andamento quando chega o próximo trigger do mesmo job, o novo trigger é pulado.

## Sumário

1. [Requisitos](#requisitos)
2. [Instalação e build](#instalação-e-build)
3. [Uso](#uso)
4. [How To](#how-to)
5. [Referência do YAML](#referência-do-yaml)
6. [Expressões de schedule](#expressões-de-schedule)
7. [Comportamento em execução](#comportamento-em-execução)
8. [API local](#api-local)
9. [Interface web](#interface-web)
10. [Publicação no arquivo de jobs](#publicação-no-arquivo-de-jobs)
11. [Shutdown](#shutdown)
12. [Logs](#logs)
13. [Rodando como serviço](#rodando-como-serviço)
14. [Segurança](#segurança)
15. [Arquitetura](#arquitetura)
16. [Desenvolvimento](#desenvolvimento)
17. [Limitações e fora de escopo](#limitações-e-fora-de-escopo)

## Requisitos

- Go `1.27.1` ou superior (campo `go` do `go.mod`), apenas para compilar.
- Linux ou macOS. O isolamento por process group (`Setpgid` e kill do grupo) existe só em sistemas Unix.
- Python 3 no `PATH` (ou outro interpretador informado em `interpreter`), apenas se você usar jobs `type: python`.
- Windows: o código tem um caminho alternativo (`internal/scheduling/process/runner_other.go`) que mata somente o processo direto, sem os netos. Esse caminho não é exercitado pelos testes do projeto; trate o Windows como não suportado.

## Instalação e build

```sh
make build        # gera bin/scheduler
```

O binário fica em `bin/scheduler`. Equivalente sem o Makefile:

```sh
go build -o bin/scheduler ./cmd/scheduler
```

Para rodar sem gerar o binário (o `make run` usa `configs/jobs.yml`):

```sh
cp configs/jobs.example.yml configs/jobs.yml
make run
# ou
go run ./cmd/scheduler -config configs/jobs.yml
```

## Uso

```sh
./bin/scheduler -config configs/jobs.yml -shutdown-timeout 30s -log-level info -web-port 8899
```

| Flag | Padrão | Validação |
|---|---|---|
| `-config` | `configs/jobs.yml` | Caminho do YAML de jobs. Arquivo inexistente ou inválido encerra com erro. |
| `-shutdown-timeout` | `30s` | Duração Go (`30s`, `2m`...). Precisa ser maior que zero; caso contrário: `usage: -shutdown-timeout must be greater than zero`. |
| `-log-level` | `info` | `debug`, `info`, `warn` ou `error` (sem diferenciar maiúsculas). Outro valor: `usage: -log-level must be debug, info, warn or error`. |
| `-web-port` | `8899` | Porta da [API local](#api-local) em `127.0.0.1`. `0` desliga: o agendador só lê o YAML e não guarda histórico. Fora de `0`-`65535`: `usage: -web-port must be between 0 (off) and 65535`. |

Com a API ligada (o padrão), a porta precisa estar livre e nenhum outro agendador pode estar publicando no mesmo arquivo de jobs; senão ele encerra com erro antes de disparar qualquer job. Se o arquivo não pode ser substituído (veja [Publicação](#publicação-no-arquivo-de-jobs)), o agendador sobe assim mesmo, só com a criação de jobs desligada. Quem só quer o agendador, como antes, usa `-web-port 0`.

Com a API ligada, a tela abre em `http://127.0.0.1:8899/` na mesma máquina (veja [Interface web](#interface-web)).

Não há outras flags. O processo roda em primeiro plano até receber `SIGINT` ou `SIGTERM`.

### Exit codes do agendador

| Código | Quando |
|---|---|
| `0` | Shutdown por sinal, ou pedido pela API (`POST /api/v1/shutdown`), em que todos os jobs em execução (e requisições da API) terminaram dentro do `-shutdown-timeout`; ou `-h`/`-help`, que imprime só o usage, sem a linha `error:`. |
| `1` | Qualquer erro: flag inválida, YAML inválido, schedule inválido, `-shutdown-timeout` esgotado com jobs ou requisições ainda em andamento, ou segundo sinal (depois de um desligamento pedido pela API, o primeiro sinal já vale como segundo); com a API ligada, também porta ocupada, arquivo de jobs em uso por outro agendador, falha do servidor HTTP e publicação incerta. A mensagem vai para o stderr com o prefixo `error:`. |

## How To

Exemplos práticos de tudo o que pode ser configurado e executado com o `agendador-go`.

### 1. Rodar um script Python com argumentos

Use `type: python` informando o caminho do script em `command` e os argumentos em `args`. Por padrão, o agendador executa com `python3`:

```yaml
jobs:
  # Executa: python3 scripts/hello.py --name world
  - name: hello-python
    schedule: "*/1 * * * *"
    type: python
    command: scripts/hello.py
    args: ["--name", "world"]
```

### 2. Usar um virtualenv ou versão específica do Python

Informe o caminho completo ou o binário desejado em `interpreter` (opcionalmente combinando com `workdir`):

```yaml
jobs:
  # Executa dentro de /srv/etl: /srv/etl/.venv/bin/python pipeline.py --full
  - name: etl-venv
    schedule: "0 3 * * *"
    type: python
    interpreter: /srv/etl/.venv/bin/python
    command: pipeline.py
    args: ["--full"]
    workdir: /srv/etl
```

### 3. Executar qualquer CLI, script binário ou ferramenta do sistema

Use `type: command` para chamar qualquer executável no `PATH` ou por caminho absoluto, passando flags em `args` (sem interpretação de shell):

```yaml
jobs:
  # Executa: curl -fsS https://api.exemplo.local/health
  - name: healthcheck
    schedule: "@every 30s"
    type: command
    command: curl
    args: ["-fsS", "https://api.exemplo.local/health"]
    timeout: 10s
```

### 4. Escolher diferentes formatos de agendamento

Você pode combinar expressões cron de 5 campos, 6 campos (segundos no início), descritores e timezone por job:

```yaml
jobs:
  # A cada 15 minutos
  - name: sync-15m
    schedule: "*/15 * * * *"
    type: command
    command: /usr/local/bin/sync-dados

  # Todo dia útil às 08:30 (horário de São Paulo, independente do TZ do host)
  - name: abertura-sp
    schedule: "CRON_TZ=America/Sao_Paulo 30 8 * * 1-5"
    type: python
    command: scripts/abertura.py

  # Com segundos no início: a cada 5 minutos, exatamente no segundo 10
  - name: coleta-precisa
    schedule: "10 */5 * * * *"
    type: command
    command: /usr/local/bin/coletar

  # Descritor de intervalo fixo
  - name: heartbeat
    schedule: "@every 1m30s"
    type: command
    command: echo
    args: ["alive"]
```

### 5. Definir timeout para evitar jobs travados

Configure `timeout` com qualquer duração Go válida (`10s`, `5m`, `1h30m`). Se o tempo estourar, todo o *process group* (incluindo processos filhos e netos) recebe `SIGKILL`:

```yaml
jobs:
  - name: importacao-limitada
    schedule: "@hourly"
    type: python
    command: scripts/importar.py
    timeout: 5m
```

### 6. Injetar variáveis de ambiente e definir diretório de trabalho

Use `env` para adicionar ou sobrescrever variáveis herdadas pelo processo e `workdir` para rodar o comando a partir de um diretório específico:

```yaml
jobs:
  - name: relatorio-csv
    schedule: "@daily"
    type: command
    command: ./gerar-relatorio
    args: ["--saida", "out/diario.csv"]
    workdir: /srv/relatorios
    env:
      LC_ALL: C
      APP_ENV: production
```

### 7. Usar recursos de shell como pipes e redirecionamentos

Por segurança, o agendador nunca passa comandos por um shell. Quando você realmente precisar de pipes (`|`), redirecionamentos (`>`), `&&` ou expansão de variáveis (`$VAR`), invoque `sh` explicitamente com `-c`:

```yaml
jobs:
  - name: contar-erros
    schedule: "@hourly"
    type: command
    command: sh
    args: ["-c", "grep -c ERROR /var/log/app.log > /tmp/erros.txt"]
```

> **Atenção:** com `sh -c`, nunca interpole dados não confiáveis na string do comando. Sempre que possível, prefira encapsular a lógica em um script dedicado (`type: python`).

### 8. Depurar saída (`stdout` e `stderr`) dos jobs pelos logs

Em nível padrão (`info`), execuções bem-sucedidas não exibem `stdout`/`stderr` e falhas exibem apenas `stderr`. Para inspecionar `stdout` e `stderr` completos (até 4 KiB nos logs), rode com `-log-level debug`:

```sh
./bin/scheduler -config configs/jobs.yml -log-level debug
```

### 9. Ajustar o tempo de espera no encerramento (graceful shutdown)

Se você tiver jobs longos que precisam de mais que os `30s` padrão para finalizar ao receber `SIGTERM`/`SIGINT`, aumente `-shutdown-timeout`:

```sh
./bin/scheduler -config configs/jobs.yml -shutdown-timeout 2m
```

- Enviar um **1º sinal** (`Ctrl+C` ou `SIGTERM`) interrompe novos disparos e aguarda os jobs em andamento até `2m`.
- Enviar um **2º sinal** aborta a espera imediatamente, mata os jobs em execução e encerra com código `1`.
- `POST /api/v1/shutdown` ([API local](#api-local)) vale como o 1º sinal: o sinal seguinte já é o 2º.

### 10. Validação automática na inicialização

O agendador não possui uma flag dedicada de *dry-run*, mas valida todo o arquivo antes de iniciar: sintaxe YAML, campos desconhecidos, nomes duplicados, `timeout` e todas as expressões de `schedule`. Se houver qualquer erro, ele imprime `error: load config: ...` no stderr e encerra imediatamente com código `1` antes de agendar qualquer job.

## Referência do YAML

O arquivo tem uma chave raiz `jobs`, uma lista. Campos desconhecidos são **rejeitados** (o parse é estrito), assim como um arquivo sem nenhum job.

| Campo | Tipo | Obrigatório | Padrão | Validação |
|---|---|---|---|---|
| `name` | string | sim | - | Não vazio e único no arquivo. |
| `schedule` | string | sim | - | Expressão aceita pelo parser (veja [Expressões de schedule](#expressões-de-schedule)). |
| `type` | string | sim | - | `python` ou `command`. |
| `command` | string | sim | - | Não vazio. Em `python`, é o caminho do script; em `command`, o executável. |
| `args` | lista de strings | não | vazia | Cada item vira um argumento, sem interpretação de shell. |
| `interpreter` | string | não | `python3` | Só tem efeito em `type: python`; é ignorado em `command`. |
| `timeout` | string | não | vazio (sem limite) | Duração Go (`30s`, `5m`, `1h30m`). Negativa é erro; `0` ou vazio significa sem limite. |
| `env` | mapa string para string | não | vazio | Variáveis somadas ao ambiente do agendador; em caso de mesma chave, a do job prevalece. |
| `workdir` | string | não | vazio | Diretório de trabalho do processo. Vazio herda o diretório do agendador. |

Como o comando é montado:

- `type: python` executa `<interpreter> <command> <args...>`.
- `type: command` executa `<command> <args...>`.

### Exemplo comentado

```yaml
jobs:
  # Script Python com argumentos e timeout.
  # Executa: python3 scripts/hello.py --name world
  - name: hello-python
    schedule: "*/1 * * * *"       # a cada minuto
    type: python
    command: scripts/hello.py
    args: ["--name", "world"]
    timeout: 30s

  # Python com interpretador específico e diretório de trabalho.
  # Executa (dentro de /srv/relatorios): python3.12 gerar.py --formato csv
  - name: relatorio-diario
    schedule: "0 6 * * *"         # todo dia às 06:00
    type: python
    interpreter: python3.12
    command: gerar.py             # resolvido a partir de workdir
    args: ["--formato", "csv"]
    workdir: /srv/relatorios
    timeout: 10m

  # CLI simples, sem shell. Executa: echo tick
  - name: echo-cli
    schedule: "@every 30s"
    type: command
    command: echo
    args: ["tick"]

  # Aplicação com flags, variáveis de ambiente, workdir e timeout.
  # Segundos opcionais: "0 */5 * * * *" = a cada 5 minutos, no segundo 0.
  - name: list-with-flags
    schedule: "0 */5 * * * *"
    type: command
    command: ls
    args: ["-l", "-a"]
    workdir: /tmp
    timeout: 1m
    env:
      LC_ALL: C
```

### Erros de validação

Os erros aparecem no stderr como `error: load config: ...` e o agendador **não inicia**. Mensagens por job vêm no formato `job "<nome>": <motivo>` (ou `job "#<posição>"` quando o `name` está vazio).

| Situação | Mensagem (trecho) |
|---|---|
| Arquivo não abre | `open config: ...` |
| YAML malformado ou campo desconhecido | `parse <arquivo>: ...` |
| Arquivo vazio ou sem jobs | `<arquivo>: no jobs defined` |
| `name` vazio | `name is required` |
| `schedule` vazio | `schedule is required` |
| `command` vazio | `command is required` |
| `type` ausente ou inválido | `unknown type "..." (want "python" or "command")` |
| `timeout` negativo | `timeout must not be negative` |
| `timeout` ilegível (ex.: `5 min`, `1d`) | `invalid timeout: ...` |
| `schedule` inválido | `invalid schedule "...": ...` |
| Nome repetido | `job "<nome>": duplicate name` |

## Expressões de schedule

O parser (`robfig/cron/v3`) aceita:

- **5 campos**: `minuto hora dia-do-mês mês dia-da-semana`, por exemplo `*/15 * * * *`.
- **6 campos** (segundos opcionais, **no início**): `segundo minuto hora dia-do-mês mês dia-da-semana`, por exemplo `0 */5 * * * *`.
- **Descritores**: `@yearly` (`@annually`), `@monthly`, `@weekly`, `@daily` (`@midnight`), `@hourly` e `@every <duração>` (por exemplo `@every 30s`, `@every 1h30m`).

Escreva sempre a expressão entre aspas no YAML (`"*/5 * * * *"`), pois `*` e `@` têm significado especial em YAML.

**Timezone:** o agendador usa o timezone local do processo (`time.Local`, ou seja, o `TZ` do ambiente ou `/etc/localtime`). O parser da biblioteca também aceita um prefixo por expressão, como `CRON_TZ=America/Sao_Paulo 0 9 * * *` ou `TZ=UTC 0 9 * * *`; esse prefixo vem da biblioteca; sozinho, sem expressão depois, é erro de configuração. Em container, o timezone padrão costuma ser UTC.

## Comportamento em execução

- **Overlap é pulado.** Se o job ainda está rodando no próximo trigger, o trigger é descartado e é logado em `WARN` (`job skipped: previous run still in progress`). Não há queue.
- **Pausa.** Pela [API local](#api-local). Pausado, os novos triggers são descartados sem log e não são repostos depois; as execuções já iniciadas terminam e os horários seguem os mesmos (um `@every` não é recontado). A pausa não sobrevive ao reinício: o agendador sempre sobe ativo.
- **Criação de job.** Pela API local, sem reiniciar: o job vai para o fim do YAML e entra no cron. Veja [Publicação no arquivo de jobs](#publicação-no-arquivo-de-jobs).
- **Histórico em memória** (só com a API ligada). O agendador guarda as execuções em andamento e as 100 últimas concluídas (pela ordem de término), com estado, horários em UTC, duração, exit code, motivo da falha e até 64 KiB de cada saída, mesmo no log level `info`; também guarda os 1.000 últimos registros do próprio log, a partir do level configurado, com até 12 KiB cada. Nada vai para o disco e um reinício recomeça vazio. A saída guardada é a que o job imprimir, inclusive segredos; o `env` do job não é guardado.
- **Timeout.** Ao estourar `timeout`, o process group inteiro recebe `SIGKILL`. O job é logado como falha com `error="job interrupted: context deadline exceeded"` e `exit_code=-1`.
- **Exit code.** Código diferente de zero é uma falha (`job failed`, log level `ERROR`). `exit_code=-1` indica que o processo foi morto por sinal ou nunca iniciou (por exemplo, executável inexistente ou `workdir` inválido; o motivo vai no campo `error`).
- **Captura de output.** Stdout e stderr são capturados separadamente, **64 KiB cada**. Acima disso mantêm-se os primeiros 64 KiB, o resto é descartado (o processo filho não trava por pipe cheio) e o resultado registra que aquele fluxo foi truncado; o log não avisa esse corte. Depois, o log aplica um corte adicional de 4 KiB (veja [Logs](#logs)).
- **Ambiente.** O processo herda o ambiente do agendador; `env` do job soma ou sobrescreve variáveis.
- **Sem shell.** Pipes (`|`), redirecionamentos (`>`), `&&`, `$VAR`, `~` e curingas (`*`) **não** são interpretados: viram argumentos literais. Caso precise explicitamente de shell, veja o exemplo com `sh -c` na seção [How To](#7-usar-recursos-de-shell-como-pipes-e-redirecionamentos).
- **Panic.** Um panic dentro da execução de um job é recuperado e logado em `ERROR` (`job panicked`); o agendador e os demais jobs continuam.

## API local

A mesma API serve a tela embutida e um agente rodando na mesma máquina. Ela escuta **somente** em `127.0.0.1`, sem login: quem consegue abrir a porta cria jobs e, portanto, executa comandos com o usuário do agendador (veja [Segurança](#segurança)).

Regras de toda requisição:

- O cabeçalho `Host` tem que ser exatamente `127.0.0.1:<porta>`. `localhost`, outro nome ou outro IP recebem `403 invalid_host`; cabeçalhos de proxy são ignorados. Não use a porta `80` (o navegador omite a porta no `Host`).
- Toda alteração (`POST`, `PUT`) exige `Content-Type: application/json`, `X-Local-Request: 1` e `Origin: http://127.0.0.1:<porta>`, inclusive de um agente. O corpo vai até 64 KiB.
- Não há CORS. `GET` nunca altera nada.

| Operação (prefixo `/api/v1`) | Sucesso |
|---|---|
| `POST /jobs` | `201 {"name":"...","published":true}`; `200` com o mesmo corpo se um job equivalente já existe. Corpo: os campos do [YAML](#referência-do-yaml). |
| `GET /scheduler` | `200 {"paused":false,"jobs":2,"writable":true}`. `writable` é `false` quando a criação está desligada desde a subida; no mais, é o resultado do último uso do arquivo, não uma nova conferência. |
| `PUT /scheduler/pause` | `{"paused":true}` pausa, `{"paused":false}` retoma; `200` com o mesmo corpo. |
| `POST /shutdown` | `202 {"stopping":true}`, e então o serviço [se encerra](#shutdown) como no primeiro Ctrl+C. Sem corpo ou `{}`; os mesmos cabeçalhos das outras alterações, `Content-Type` inclusive. |
| `GET /runs` | Execuções, início mais recente primeiro, sem a saída: `id`, `job`, `state` (`running`, `finished`, `failed`, `panicked`), `started_at`, `ended_at`, `duration_ms`, `exit_code`, `error`. |
| `GET /runs/{id}` | O mesmo, mais `stdout`, `stderr`, `stdout_truncated`, `stderr_truncated`. Em andamento, os campos finais são `null`. |
| `GET /logs` | Log do serviço, mais recente primeiro: `id`, `time`, `level`, `message`, `attributes`, `truncated`; `dropped` avisa que registros antigos já saíram. |

As listas aceitam `?limit=` (padrão 50, máximo 100) e `?before=<next>`; `next` é `null` na última página.

Exemplos (agente local):

```sh
BASE=http://127.0.0.1:8899
change() { curl -sS -H "Origin: $BASE" -H 'X-Local-Request: 1' -H 'Content-Type: application/json' "$@"; }

change -d '{"name":"lembrete","schedule":"@hourly","type":"command","command":"echo","args":["ok"]}' $BASE/api/v1/jobs
change -X PUT -d '{"paused":true}'  $BASE/api/v1/scheduler/pause
change -X PUT -d '{"paused":false}' $BASE/api/v1/scheduler/pause
change -X POST $BASE/api/v1/shutdown   # encerra o serviço
curl -sS $BASE/api/v1/scheduler
curl -sS "$BASE/api/v1/runs?limit=10"
curl -sS $BASE/api/v1/logs
```

Se a resposta de uma criação se perder, repita o mesmo pedido: ele responde `200` se o job já foi publicado.

Depois do `202` do desligamento a porta fecha. Repetir o pedido não acelera nem corta nada: se o servidor ainda o atender, responde `503 stopping` (chamadas simultâneas podem receber `202`); o normal é a conexão ser recusada ou encerrada sem resposta, o que o cliente deve tratar como "já está desligando".

Todo erro tem `code`, `message` e `request_id` (que aparece no log nas falhas do serviço); `invalid_job` traz também `field`:

```json
{"code":"invalid_job","message":"Expressão de agendamento inválida","request_id":"...","field":"schedule"}
```

| Status | `code` |
|---|---|
| 400 | `invalid_json` (inclui campo desconhecido, repetido ou de outro tipo), `invalid_limit`, `invalid_cursor` |
| 403 | `invalid_host`, `invalid_origin`, `missing_local_header` |
| 404 | `not_found`, `run_not_found` (desconhecida ou já fora do histórico) |
| 405 | `method_not_allowed` |
| 409 | `name_conflict`, `config_changed`, `unsupported_edit` |
| 410 | `cursor_expired` (recomece pela primeira página) |
| 413 / 415 | `body_too_large` / `json_required` |
| 422 | `invalid_job` |
| 503 | `config_not_writable` (criação desligada desde a subida; o motivo está no log), `config_write_failed` (nada mudou), `commit_uncertain`, `stopping`, `request_timeout` |
| 500 | `internal` |

As mensagens são textos fixos: caminhos e trechos da entrada ficam só no log. No `error` de uma execução aparecem apenas o código de saída, o sinal, o timeout ou o cancelamento; o resto vira um aviso para olhar o log. Algumas respostas do servidor HTTP do Go não seguem esse formato: a recusa antes da API (cabeçalho acima de 16 KiB, `Host` ausente ou malformado) e o redirect `307` do `ServeMux` para um caminho com `//` (corpo em HTML, ou vazio).

## Interface web

Com a API ligada, abra `http://127.0.0.1:8899/` no navegador da mesma máquina. A tela vem embutida no binário (`internal/http/server/ui`, `go:embed`): não há build de frontend, dependência de CDN nem arquivo para instalar. Ela usa o mesmo `/api/v1` de um agente local (veja [API local](#api-local)), então não existe um segundo caminho para o YAML.

A tela fica atrás do mesmo guard da API: `Host` exato, `Content-Security-Policy` com `default-src 'self'`, `nosniff` e `private, no-store`. Não há script nem estilo inline; os assets são `/app.js`, `/core.js`, `/views.js`, `/styles.css` e `/favicon.svg`.

| Tela | O que mostra |
|---|---|
| **Início** (`#/`) | Estado (ativo, pausado ou encerrando), número de jobs, criação ligada/desligada, o botão de pausar/retomar e o botão Desligar. A pausa pede confirmação e avisa que vale só até o serviço reiniciar. O formulário de novo job usa os mesmos campos do YAML (`name`, `schedule`, `type`, `command`, `args`, `env`, `timeout`, `workdir`, `interpreter`). |
| **Execuções** (`#/execucoes`) | As execuções sem a saída; cada linha abre o detalhe com `stdout`, `stderr`, truncamento, exit code, duração e motivo. Uma execução em andamento aparece como tal e se completa sozinha. |
| **Log do serviço** (`#/log`) | Os registros do log, com o aviso quando os mais antigos saíram do anel. |

Detalhes de uso:

- **Confirmação:** o formulário só mostra sucesso depois da resposta da API, nunca antes. Erro de validação aparece junto do campo (`field`), e `409 name_conflict` e `200` de job equivalente têm mensagens próprias.
- **Criação desligada:** com `writable:false` (arquivo que não pode ser substituído), o formulário fica desabilitado com o motivo; pausar, desligar e consultar continuam.
- **Desligar:** o botão pede confirmação, no mesmo padrão da pausa, e faz o mesmo que o primeiro `SIGINT`/`SIGTERM`, por `POST /api/v1/shutdown`: o serviço e a tela saem do ar, as execuções em andamento terminam dentro do `-shutdown-timeout` e, para voltar, é preciso iniciar o processo de novo. Depois do `202` (ou de um `503 stopping`) a tela entra num estado final e não consulta mais a API.
- **Estado `encerrando`:** a API não tem um campo para ele; a tela o mostra quando uma mutação ou o desligar responde `503 stopping`.
- **Hash inválido:** um endereço como `#/execucoes/%ZZ` abre a mensagem de execução desconhecida, com o caminho de volta, sem quebrar a navegação.
- **Leitura e polling:** cada tela visível consulta no máximo uma vez a cada 2 s, e só com a aba visível. Nada é alterado por `GET`.
- **Escape:** nome de job e saída passam por `textContent`; HTML e `<script>` aparecem como texto.
- **Histórico:** as listas paginam por cursor. Um cursor expirado (`410`) e uma execução que saiu do histórico (`404`) mostram uma mensagem e a opção de recomeçar.
- **Acessibilidade:** navegação por teclado, foco visível e rótulos em todos os campos. Em tela estreita, as tabelas viram blocos.

## Publicação no arquivo de jobs

Vale com a API ligada.

- **Entrada:** um objeto JSON com os mesmos campos, tipos e padrões do YAML, com até 64 KiB. Campo desconhecido, repetido ou com outra caixa é erro. Nome, schedule, command, interpreter, workdir e chaves de `env` não aceitam caracteres de controle; o nome não começa nem termina com espaço; chave de `env` não pode ser vazia nem ter `=`; nenhum valor aceita byte nulo.
- **Mesmo nome:** conteúdo equivalente (interpretador padrão omitido, lista ou mapa vazio) não grava de novo; conteúdo diferente é conflito. Um job nunca é sobrescrito.
- **Arquivo:** o job novo entra no fim da lista `jobs`; os bytes que já estavam lá não são reescritos, então comentários e ordem ficam como estavam (um comentário de rodapé passa a ficar antes do job novo). Só é aceito um arquivo com um documento e a lista escrita um item por linha; lista entre colchetes, `---` extra ou `...` no fim são recusados (a leitura continua funcionando).
- **Gravação:** arquivo temporário no mesmo diretório, `fsync`, `rename` e `fsync` do diretório, preservando dono, grupo e permissões. O arquivo precisa ser regular (não um link simbólico), gravável (com permissão de escrita para o dono e para o agendador, fora de montagem somente leitura), sem hard link extra nem ACL POSIX, num diretório onde o agendador crie arquivos e que outros usuários não possam escrever. Um arquivo `<jobs>.lock` ao lado impede dois processos de publicar no mesmo arquivo. Linux e macOS (no macOS, ACLs não são verificadas).
- **Criação desligada:** se uma dessas condições falha na subida (ou o sistema não é Linux nem macOS), o agendador sobe com a API, o agendamento, o histórico e a pausa; `writable` fica `false`, criar um job responde `503 config_not_writable` sem tocar no arquivo, e o log da subida traz um aviso com o motivo, sem caminhos. Corrija e reinicie para voltar a criar.
- **Edição manual:** se o arquivo mudou desde que o agendador subiu, a publicação é recusada e nada é sobrescrito; reinicie para reconciliar. Um editor que ignore a trava ainda pode gravar no instante entre a última conferência e o `rename`.
- **Falha depois do `rename`:** o estado fica incerto; o serviço deixa de admitir execuções e de aceitar mudanças e pede o encerramento. Na próxima subida o arquivo é a verdade.

## Shutdown

Encerrar o processo para o agendador e a API juntos.

1. **Primeiro sinal** (`SIGINT` ou `SIGTERM`): o agendador deixa de admitir execuções (de forma definitiva: não há como retomar), para de disparar novos jobs e espera os que estão rodando terminarem, por até `-shutdown-timeout`. Com a API ligada, no mesmo instante ela recusa alterações (`503 stopping`; uma gravação já em andamento termina antes), fecha a porta e espera, no mesmo prazo, as respostas em andamento.
2. **Se o prazo esgotar**: os jobs ainda ativos são mortos (`SIGKILL` no process group inteiro, filhos e netos incluídos) e o agendador sai com código `1`.
3. **Segundo sinal**: aborta a espera na hora, corta as conexões, mata os jobs em execução e sai com código `1`. Os jobs rodam em process groups próprios e não recebem o Ctrl+C do terminal; por isso o agendador os mata explicitamente em vez de deixar o processo morrer e orfanar os filhos.

**Pela API:** `POST /api/v1/shutdown` responde `202` e segue o mesmo caminho do primeiro sinal, com o mesmo prazo e os mesmos códigos de saída. Um `SIGINT` ou `SIGTERM` depois dele já vale como segundo sinal. Não há como religar pela API: o processo termina. Com `-web-port 0`, não há API.

Se todos os jobs (e requisições) terminarem dentro do prazo, o exit code é `0`. Uma conexão aberta sem nenhuma requisição pode segurar o encerramento por alguns segundos.

O agendador também se encerra sozinho, com código `1`, se o servidor HTTP falhar ou se uma publicação ficar incerta (`scheduler degraded` no log).

## Logs

O agendador usa `log/slog` em formato texto (`chave=valor`) e escreve os logs no **stdout**. Erros fatais de inicialização vão para o stderr.

| Log level | Mensagens |
|---|---|
| `debug` | `job output`: stdout (e, em execuções bem-sucedidas, também stderr) de cada execução. |
| `info` | `job registered`, `scheduler started`, `job started`, `job finished` (com `exit_code` e `duration`), `shutting down`. |
| `warn` | `job skipped: previous run still in progress`. |
| `error` | `job failed` (com `exit_code`, `duration`, `error` e `stderr`) e `job panicked`. |

Nas falhas, o stderr aparece no log `ERROR` e o stdout só no `DEBUG`. Em execuções bem-sucedidas, nenhum output aparece abaixo do log level `debug`.

Cada campo de output (`stdout`, `stderr`) é cortado em **4 KiB** nos logs, respeitando o limite de caractere UTF-8, e termina com `...(truncated)`.

Com a API ligada aparecem também `web interface listening` (com a URL), `scheduler paused`, `scheduler resumed`, `web request failed` (`error`, com `request_id`) e `scheduler degraded` (`error`). A API devolve o log em [`GET /api/v1/logs`](#api-local); com `systemd`, o journal continua guardando o histórico completo.

## Rodando como serviço

### systemd

Use um usuário dedicado, dono do arquivo de jobs e do diretório dele (a API grava ali um temporário e o `jobs.yml.lock`):

```sh
sudo useradd --system --no-create-home --shell /usr/sbin/nologin agendador
sudo install -d -o agendador -g agendador -m 750 /etc/agendador
sudo install -o agendador -g agendador -m 640 configs/jobs.yml /etc/agendador/jobs.yml
```

`/etc/systemd/system/agendador.service`:

```ini
[Unit]
Description=Agendador de jobs
After=network.target

[Service]
User=agendador
ExecStart=/opt/agendador/bin/scheduler -config /etc/agendador/jobs.yml -shutdown-timeout 30s -web-port 8899
WorkingDirectory=/opt/agendador
KillSignal=SIGTERM
# O padrão (control-group) manda SIGTERM a todo o cgroup, inclusive aos jobs (que rodam em process
# groups próprios), e atropela o graceful shutdown. Com mixed, o SIGTERM vai só ao
# agendador e o SIGKILL final do systemd vai a todo o cgroup.
KillMode=mixed
# Maior que -shutdown-timeout, para o agendador terminar sozinho antes do SIGKILL do systemd.
TimeoutStopSec=45s
Restart=on-failure
RestartSec=5s

[Install]
WantedBy=multi-user.target
```

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now agendador
journalctl -u agendador -f
```

Com `Restart=on-failure`, um desligamento pedido pela API que termina com `0` deixa o serviço parado (religue com `systemctl start agendador`); se o prazo estourar, o código é `1` e o systemd sobe o serviço de novo.

A opção mais restrita é o arquivo continuar sendo do `root`, somente leitura para o usuário do serviço (`root:agendador`, `640`): o agendador sobe com a [criação de jobs desligada](#publicação-no-arquivo-de-jobs), ou sem API nenhuma com `-web-port 0`.

### Docker

Exemplo mínimo (apenas um trecho ilustrativo; ajuste a imagem do Go para a versão do seu `go.mod`). A imagem final inclui o Python para jobs `type: python` (para imagens apenas com `type: command`, é possível usar `FROM scratch` com usuário não-root):

```dockerfile
# syntax=docker/dockerfile:1
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /scheduler ./cmd/scheduler

FROM python:3-slim
RUN useradd --system --no-create-home --uid 10001 agendador
COPY --from=build /scheduler /usr/local/bin/scheduler
COPY scripts/ /app/scripts/
WORKDIR /app
USER agendador
ENTRYPOINT ["scheduler"]
CMD ["-config", "/etc/agendador/jobs.yml", "-web-port", "0"]
```

```sh
docker build -t agendador .
docker run --rm \
  -v "$PWD/configs/jobs.yml:/etc/agendador/jobs.yml:ro" \
  -e TZ=America/Sao_Paulo \
  --init \
  agendador
```

O exemplo roda **sem a API** (`-web-port 0`): o `127.0.0.1` de dentro do contêiner pertence ao contêiner, então a API não seria alcançável do host por `-p` (e, com o arquivo montado somente leitura, não criaria jobs). Não abra a rede (nem proxy, túnel ou encaminhamento de porta) para contornar isso: quem alcança a API executa comandos. Para usar a API, rode o binário direto na máquina.

Use `--init` (ou `tini`): sem um init, o agendador vira o PID 1 e não recolhe netos órfãos, que viram *zombies*. No Compose, o equivalente é `init: true` no serviço.

O `docker stop` envia `SIGTERM` ao PID 1 e espera 10 s por padrão; para usar um `-shutdown-timeout` maior, passe `--stop-timeout` (ou `stop_grace_period` no Compose). Se a imagem não tiver dados de timezone (`tzdata`), o `TZ` pode não ter efeito.

## Segurança

- **O YAML é confiável.** Quem pode editá-lo executa comandos arbitrários com as permissões do usuário que roda o agendador. Restrinja a escrita no arquivo (por exemplo, `chmod 640`) e no diretório dele e dos scripts.
- **A API local vem ligada e não tem login.** Qualquer processo ou usuário da máquina que alcance `127.0.0.1:8899` cria jobs, ou seja, executa comandos como o usuário do agendador, lê saídas e log e desliga o serviço. Em máquina compartilhada, ou se o agendador roda como `root`, use `-web-port 0`.
- Os jobs rodam com o mesmo usuário do agendador: com a API ligada, um job pode alterar o arquivo de jobs e chamar a API.
- A API se protege de páginas web (Host exato contra DNS rebinding; `Origin` e `X-Local-Request` nas alterações; sem CORS), não de quem já roda código na máquina. Não a exponha por proxy, túnel ou compartilhamento de porta.
- Rode o agendador com um usuário sem privilégios, nunca como root sem necessidade.
- O ambiente do agendador é herdado pelos jobs; não deixe segredos que eles não precisam nesse ambiente.
- Os logs podem conter trechos de stdout/stderr dos jobs (até 4 KiB por campo). Se um job imprime dados sensíveis, esses dados chegam ao log (stderr em falhas e, em `debug`, também o stdout).

## Arquitetura

```
cmd/scheduler                     composition root: sinais, logger, injeção das dependências e saída de eventos/erros
internal/http/server              driver adapter HTTP: a API local /api/v1 e a tela embutida (go:embed)
config                            carregamento e validação das flags/configurações da CLI
internal/scheduling               domínio: entidades (Job, Result, Event), erros sentinela, ports e service (UseCase)
internal/scheduling/jobfile       driven adapter YAML das ports JobLoader e JobPublisher
internal/scheduling/process       driven adapter os/exec da port Runner
internal/scheduling/trigger       driven adapter robfig/cron das ports Scheduler e ScheduleValidator
internal/scheduling/history       histórico em memória: execuções (port Observer) e log do serviço (slog.Handler)
internal/scheduling/mock          test doubles das ports do domínio
integration_suite                 testes de integração por fluxo de negócio (tag integration)
```

Ports (`internal/scheduling/scheduling.go`):

- `UseCase`: `Start(ctx, configPath)`, `CloseAdmission()`, `Stop(ctx)`, `SetPaused(ctx, paused)`, `State(ctx)`, `Status(ctx)`, `Publish(ctx, j)`, `Degraded()`
- `JobPublisher`: `Verify(ctx)`, `Stage(ctx, j)`, que devolve um `StagedJob` (`Commit()`, `Discard()`)
- `JobLoader`: `Load(ctx, path) ([]Job, error)`
- `ScheduleValidator`: `Validate(ctx, s) error`
- `Runner`: `Run(ctx, j) (Result, error)`
- `Scheduler`: `Prepare(ctx, j, fn)` (valida o horário e devolve a função que instala a entrada), `Start(ctx)`, `Stop(ctx)`
- `Observer`: `Observe(ctx, e)`

A direção das dependências é sempre dos adapters **para** o pacote de domínio `internal/scheduling`; o domínio não importa nenhum outro pacote do projeto nem frameworks/loggers. A API recebe por interface o que usa (inclusive as consultas do histórico, cujos tipos ela importa). Só `cmd/scheduler` monta os adapters concretos e leva `Event`/erros para o histórico, para os logs (`slog`) e para o código de saída. O loader recebe a validação de schedule por injeção (`ScheduleValidator`, implementada por `trigger.Validator`), mantendo-o independente da biblioteca de cron.

Quem decide se um trigger vira execução é o service (estado ativo/pausado/encerrando e uma execução por nome de job), não o adapter de cron. O contrato dos eventos está no comentário de `scheduling.Event`.

### Como acrescentar um novo tipo de job

1. Em `internal/scheduling/scheduling.go`, adicione a constante `JobType` e aceite-a em `Job.Validate()`.
2. Em `Job.Argv()` (mesmo arquivo), devolva o executável e os argumentos desse tipo.
3. Se o tipo precisar de campo novo no YAML, acrescente-o em `jobDTO` e em `toJob` (`internal/scheduling/jobfile/loader.go`), em `encodeItem` (`jobfile/writer.go`), em `scheduling.Job` e em `Equivalent`, `ValidateNew` e `clone` (`internal/scheduling/definition.go`).
4. Acrescente testes em `internal/scheduling/job_test.go` e `internal/scheduling/jobfile/loader_test.go`, documente o tipo neste README e atualize `configs/jobs.example.yml`.

O runner (`internal/scheduling/process`) não precisa mudar enquanto o novo tipo se resumir a "um executável com argumentos".

## Desenvolvimento

| Alvo | O que faz |
|---|---|
| `make build` | Compila para `bin/scheduler`. |
| `make test` | `go test ./... -count=1`, com `-race` quando há cgo e `gcc`. |
| `make test/integration` | Roda `integration_suite/` com `-tags integration` e `AGENDADOR_INTEGRATION=1`. |
| `make cover` | Gera `coverage.out` e **falha se o coverage total for menor que 80%**. |
| `make vet` | `go vet -tags integration ./...`. |
| `make lint` | `golangci-lint run ./...` (config em `.golangci.yml`). Pré-requisito: [golangci-lint v2](https://golangci-lint.run/) instalado no `PATH`; não é dependência do binário. |
| `make run` | `go run ./cmd/scheduler -config configs/jobs.yml`. |

A suíte de integração compila o binário e o executa em portas livres do loopback. Os testes do executor (`internal/scheduling/process`) e da suíte de integração dependem de utilitários Unix (por exemplo, `sh`, `sleep`, `echo`) e dos recursos de process group; não rodam em Windows.

O aceite da tela (`integration_suite/ui_flow_test.go`) dirige um Chromium headless pelo Playwright, sempre com `headless: true` (não há servidor X). Ele usa o módulo `playwright` que estiver no `NODE_PATH` ou no cache do `npx`, e um navegador do cache `~/.cache/ms-playwright`; sem isso, o teste é pulado com o motivo no lugar de aprovar a tela sem navegador. Nada disso é dependência do binário: a tela em si é HTML, CSS e JS embutidos.

## Limitações e fora de escopo

- Sem hot reload: alterar o YAML à mão exige reiniciar o agendador (só os jobs criados pela API entram na hora).
- A API não edita nem remove jobs, não dispara um job na hora, não tem login e só atende `127.0.0.1`. A tela e a API desligam o serviço (botão Desligar e `POST /api/v1/shutdown`).
- Sem retry automático de jobs que falharam.
- Sem metrics.
- Sem persistência: o histórico de execuções e de log fica só em memória, e triggers perdidos enquanto o agendador estava parado não são recuperados.
- Sem queue: triggers que coincidem com uma execução em andamento são descartados.
- Sem execução por shell; veja [Como usar `sh -c` no How To](#7-usar-recursos-de-shell-como-pipes-e-redirecionamentos) para o caso em que você a quer explicitamente.
