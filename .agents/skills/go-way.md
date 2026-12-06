---
name: "go-way"
description: "Estipula regras para desenvolvimento de aplicações em Go."
---

Go Way

1. Estrutura e Design de Pacotes

- Pacotes como provedores: Pacotes devem fornecer algo (uma funcionalidade de negócio, como `internal/book`) em vez de apenas conter arquivos genéricos (como `models` ou `utils`).
- Arquitetura que grita: A estrutura do diretório deve indicar claramente o domínio do projeto (ex: `internal/book`) e não a tecnologia utilizada.
- Proteção de código: Utilize o pacote `internal` para encapsular regras de negócio (domínio e seus driven adapters, como `internal/book/` e `internal/book/postgres/`) e driver adapters (`internal/http/`, `internal/event/`) que não devem ser importados por outros projetos.

2. Tipagem e Lógica de Negócio

- Tipos específicos: Use o sistema de tipos a seu favor, criando tipos customizados para domínios importantes (ex: type category int) para aumentar a legibilidade e segurança.
- Semântica de valor vs. ponteiros:
 - Use semântica de valor para objetos que representam dados e entidades (como `Book`), inclusive em assinaturas de `UseCase` e `Repository`.
 - Use ponteiros para objetos que representam comportamentos, serviços ou APIs (como `*service`, `Service` ou adapters de `Repository`).

3. Interfaces e Composição

- Interfaces pequenas: Prefira interfaces pequenas (ex: Reader, Writer) que podem ser compostas para formar comportamentos mais complexos.
- Programação para interfaces: O código deve depender de interfaces, não de implementações concretas, facilitando a substituição e o teste.

4. Tratamento de Erros e Contexto

- Contexto obrigatório: Todas as funções de negócio devem receber context.Context como primeiro parâmetro para permitir traces e timeouts.
- Erros como retorno: O último valor de retorno deve sempre ser um error.
- Fluxo de saída: Os erros não devem ser tratados em camadas intermediárias; eles devem ser retornados até a camada principal (main), que serve como porta de entrada e saída da aplicação.

5. Camadas e Transformação

- Separação de responsabilidades: Camadas de domínio devem ser puras (sem tags JSON), enquanto camadas externas (HTTP) cuidam das transformações de dados (37:30 - 38:07).
- Unidirecionalidade: Importações devem seguir uma única direção (ex: main > http > service > repository), evitando dependências circulares.

6. Nomes de Pacotes e Tipos

- Pacote de adapter leva o nome do papel, não da biblioteca: `internal/http/server`, não `internal/http/fiber`. Nome igual ao da lib obriga apelido no import (`gofiber`), e o apelido é cheiro de nome errado. Importe a lib com o nome natural.
- Apelido de import só quando for inevitável (ex.: o pacote de instrumentação de uma lib se chama igual a ela: `fibertrace`, `kafkatrace`, `sqltrace`). Antes de criar um, tente renomear o pacote local.
- Tipo se chama pelo que é, não por um genérico: `ErrorMessage` (corpo de erro), não `DefaultResponse`. Aplique a mesma lógica aos nomes de arquivo (`response.go` com só erros pede outro nome).

7. Testes

- Teste de integração é organizado por FLUXO de negócio (ex.: `integration_suite/`), não por tecnologia. Proteja-o com build tag `integration` e uma variável de ambiente, e exponha um alvo próprio (`make test/integration`).
- Ida e volta com broker ou banco real dentro do pacote do adapter é teste de serviço: arquivo `service_broker_test.go` com a tag `integration`, não `integration_test.go`.
- Não duplique teste: cada comportamento é testado uma vez, na camada que o possui. Não teste o parsing de uma lib que já tem teste próprio.
- Teste de tracing usa o tracer de teste do próprio SDK (ex.: `mocktracer`) e checa pai/filho de spans, ausência de dado pessoal e comportamento sem header de contexto; não monte helper próprio.
- Rode sempre com o detector de corrida (`go test -race ./...`) e `go vet -tags integration ./...`.

8. Telemetria e dado pessoal

- Antes de escolher uma lib, veja o que os outros serviços da organização já usam. Telemetria raramente é trocada: prefira o SDK oficial do APM adotado (com os contribs de HTTP, mensageria e `database/sql`) a uma camada própria com propagação de contexto escrita à mão.
- Ligue o tracer em `main` por uma flag de ambiente (ex.: `TRACING_ENABLED`); endereço do agente, amostragem, serviço e env vêm das variáveis padrão do SDK, sem chaves próprias.
- Span nunca leva texto de erro nem valor de parâmetro: configure o driver SQL para não registrar o erro no span, e no consumo de mensagens só marque o span como erro, sem a mensagem. Se o middleware HTTP registra o erro que o handler retorna, o handler traduz o erro para o corpo de resposta e não devolve o erro cru.
- Crie span só para o que tem pai: ignore conexão, ping, prepare, close, begin, commit e rollback para não gerar traces órfãos. Rotas públicas (`/health`) e requisições rejeitadas por autenticação não geram span.

9. Entrega e revisão

- Cada commit compila e passa no `vet`. Com PRs empilhados, se uma decisão do review muda o que um PR de baixo introduziu, reescreva o histórico (`rebase -i --update-refs`) em vez de empilhar commit de correção, para o PR de baixo nunca carregar o que foi removido depois.
- Evidência nos PRs é a funcionalidade rodando (curl, linhas no banco, mensagens e headers na fila, trace), não a saída de testes.
- Dockerfile otimizado: cache mounts do BuildKit, `-trimpath -ldflags='-s -w'`, imagem final mínima (`scratch` quando possível) e usuário não root.
