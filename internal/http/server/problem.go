package server

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"strconv"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/history"
)

// problem is an error response. Its message is fixed text: internal errors carry paths and pieces of
// the input, which stay in the service log.
type problem struct {
	status  int
	code    string
	message string
}

var (
	problemInvalidHost        = problem{403, "invalid_host", "Host não permitido: use o endereço local 127.0.0.1 com a porta do serviço"}
	problemInvalidOrigin      = problem{403, "invalid_origin", "Origin ausente ou diferente do endereço local"}
	problemMissingLocalHeader = problem{403, "missing_local_header", "Envie o cabeçalho X-Local-Request: 1"}
	problemJSONRequired       = problem{415, "json_required", "Envie Content-Type: application/json"}
	problemBodyTooLarge       = problem{413, "body_too_large", "O corpo passa de 64 KiB"}
	problemInvalidJSON        = problem{400, "invalid_json", "JSON inválido, incompleto ou com campo desconhecido, repetido ou de outro tipo"}
	problemMethodNotAllowed   = problem{405, "method_not_allowed", "Método não permitido neste endereço"}
	problemNotFound           = problem{404, "not_found", "Endereço desconhecido"}
	problemInvalidLimit       = problem{400, "invalid_limit", "limit deve ser um número inteiro maior que zero"}
	problemInvalidCursor      = problem{400, "invalid_cursor", "Cursor inválido"}
	problemCursorExpired      = problem{410, "cursor_expired", "O cursor expirou: recomece pela primeira página"}
	problemRunNotFound        = problem{404, "run_not_found", "Execução desconhecida ou já fora do histórico"}
	problemInvalidJob         = problem{422, "invalid_job", "Definição de job inválida"}
	problemNameConflict       = problem{409, "name_conflict", "Já existe um job com esse nome e outra definição"}
	problemConfigChanged      = problem{409, "config_changed", "O arquivo de jobs mudou fora do serviço: reinicie para reconciliar"}
	problemUnsupportedEdit    = problem{409, "unsupported_edit", "O arquivo de jobs não pode ser alterado com segurança"}
	problemWriteFailed        = problem{503, "config_write_failed", "O arquivo de jobs não foi gravado; nada mudou"}
	problemNotWritable        = problem{503, "config_not_writable", "A criação de jobs está desligada: o arquivo de jobs não pode ser substituído (o motivo está no log da subida)"}
	problemCommitUncertain    = problem{503, "commit_uncertain", "A gravação ficou incerta e o serviço está encerrando: confira depois de reiniciar"}
	problemStopping           = problem{503, "stopping", "O serviço está encerrando"}
	problemRequestTimeout     = problem{503, "request_timeout", "A requisição foi cancelada antes de concluir; nada mudou"}
	problemInternal           = problem{500, "internal", "Erro interno"}
)

// fieldMessages says what is wrong with each field of invalid_job, without repeating the input.
var fieldMessages = map[string]string{
	"name":        "Nome inválido: obrigatório, sem espaço nas pontas e sem caracteres de controle",
	"schedule":    "Expressão de agendamento inválida",
	"type":        "Tipo inválido: use python ou command",
	"command":     "Comando inválido: obrigatório e sem caracteres de controle",
	"args":        "Argumentos inválidos: texto UTF-8 sem byte nulo",
	"interpreter": "Interpretador inválido: sem caracteres de controle",
	"timeout":     "Timeout inválido: use uma duração como 30s ou 5m",
	"env":         "Variáveis de ambiente inválidas: chave sem '=' nem controle, valor sem byte nulo",
	"workdir":     "Diretório de trabalho inválido: sem caracteres de controle",
}

// problemFor translates an error of the use case or of the history. The order matters: one error can
// match more than one case.
func problemFor(err error) problem {
	for _, c := range []struct {
		is   error
		then problem
	}{
		{scheduling.ErrCommitUncertain, problemCommitUncertain},
		{scheduling.ErrStopping, problemStopping},
		{scheduling.ErrMalformedJob, problemInvalidJSON},
		{scheduling.ErrInvalidJob, problemInvalidJob},
		{scheduling.ErrNameConflict, problemNameConflict},
		{scheduling.ErrConfigChanged, problemConfigChanged},
		{scheduling.ErrUnsupportedEdit, problemUnsupportedEdit},
		{scheduling.ErrWriteFailed, problemWriteFailed},
		{scheduling.ErrReadOnly, problemNotWritable},
		{context.Canceled, problemRequestTimeout},
		{context.DeadlineExceeded, problemRequestTimeout},
		{history.ErrInvalidCursor, problemInvalidCursor},
		{history.ErrCursorExpired, problemCursorExpired},
		{history.ErrRunNotFound, problemRunNotFound},
	} {
		if errors.Is(err, c.is) {
			return c.then
		}
	}
	return problemInternal
}

type problemBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
	Field     string `json:"field,omitzero"`
}

func writeProblem(w http.ResponseWriter, p problem) {
	writeJSON(w, p.status, problemBody{Code: p.code, Message: p.message, RequestID: w.Header().Get(requestIDHeader)})
}

// fail answers with the problem that err stands for. Failures of the service or of the job file are
// logged with the request ID; the caller's own mistakes are not.
func (s *Server) fail(w http.ResponseWriter, err error) {
	p := problemFor(err)
	id := w.Header().Get(requestIDHeader)
	switch p {
	case problemInternal, problemConfigChanged, problemUnsupportedEdit, problemWriteFailed, problemCommitUncertain:
		s.cfg.Logger.Error("web request failed", "request_id", id, "code", p.code, "error", err)
	}
	body := problemBody{Code: p.code, Message: p.message, RequestID: id}
	if p == problemInvalidJob {
		body.Field = scheduling.FieldOf(err)
		if m, ok := fieldMessages[body.Field]; ok {
			body.Message = m
		}
	}
	writeJSON(w, p.status, body)
}

// writeJSON escapes HTML characters and replaces invalid UTF-8, which a job name can hold.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v, jsontext.EscapeForHTML(true), jsontext.AllowInvalidUTF8(true))
	if err != nil {
		status, body = http.StatusInternalServerError, []byte(`{"code":"internal","message":"Erro interno"}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body))) // complete on the wire even if flushed early
	w.WriteHeader(status)
	_, _ = w.Write(body) // the client is gone; there is nobody left to tell
}
