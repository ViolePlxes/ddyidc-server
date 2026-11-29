package kkidc

import (
	"errors"
	"strconv"
	"strings"
	"unicode"

	"ddyidc/internal/upstream/provider/contracts"
)

// Customer-facing wording policy.
//
// Anything this file returns can reach a customer: the quote endpoint, the order
// flow, instance actions and renewal all surface provider errors verbatim. The
// module therefore never names the supplier, the module id or the upstream
// instance prefix. Diagnostics live in the numeric code, in
// contracts.ProcurementFailure and in the operator-facing admin pages — never in
// the sentence a customer reads.
var failureMessages = map[int]string{
	-1:    "服务校验未通过，请联系客服处理",
	400:   "所选配置未通过校验，请返回重新选择",
	402:   "该区域当前不可用，请联系客服",
	404:   "所选配置或实例不存在，请刷新后重试",
	10001: "服务暂时无法完成该操作",
}

// translate keeps the upstream code as a neutral "错误码" so support can search it,
// but never forwards raw upstream free text.
func translate(err error) error {
	var failure *Failure
	var status *StatusError
	switch {
	case errors.Is(err, ErrCredentials):
		return errors.New("服务配置尚未完成，请联系客服")
	case errors.As(err, &failure):
		base, ok := failureMessages[failure.Code]
		if !ok {
			base = "服务暂时无法完成该操作"
		}
		if detail := safeMessage(failure.Msg); detail != "" {
			return errors.New(base + "：" + detail)
		}
		return errors.New(base + "（错误码 " + strconv.Itoa(failure.Code) + "）")
	case errors.As(err, &status):
		return errors.New("服务暂时不可用（HTTP " + strconv.Itoa(status.Status) + "），请稍后重试")
	case errors.Is(err, ErrConnection):
		return errors.New("服务连接失败，请稍后重试")
	default:
		return err
	}
}

// insufficientBalanceKeywords are the vendor phrases observed for a prepaid
// account that cannot cover a charge. The account has no balance endpoint, so a
// rejected write is the only signal we ever receive.
var insufficientBalanceKeywords = []string{"余额", "不足", "欠费", "insufficient", "balance", "arrear"}

// isInsufficientBalance reports whether an upstream rejection is a funding
// failure. It is only consulted for an explicit vendor rejection, never for a
// transport error, so it can never turn an unknown outcome into a "nothing was
// charged" claim.
func isInsufficientBalance(err error) bool {
	var failure *Failure
	if !errors.As(err, &failure) {
		return false
	}
	lowered := strings.ToLower(failure.Msg)
	for _, keyword := range insufficientBalanceKeywords {
		if strings.Contains(lowered, keyword) {
			return true
		}
	}
	return false
}

// brandMarkers must never appear in customer-facing text. When an upstream
// sentence carries one, the sentence is dropped instead of being rewritten.
var brandMarkers = []string{"快快", "kkidc", "kk-"}

// safeMessage returns the vendor's own sentence only when it is a short,
// readable business explanation with no brand, URL, address, opaque token or
// credential vocabulary.
func safeMessage(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" || len([]rune(text)) > 80 {
		return ""
	}
	lowered := strings.ToLower(text)
	for _, banned := range []string{"http://", "https://", "key=", "token", "secret", "password", "@", "sign"} {
		if strings.Contains(lowered, banned) {
			return ""
		}
	}
	for _, marker := range brandMarkers {
		if strings.Contains(lowered, marker) {
			return ""
		}
	}
	for _, r := range text {
		if r == '\n' || r == '\r' || r == '\t' || !unicode.IsPrint(r) {
			return ""
		}
	}
	// A 32+ character hex or base64 run is a credential or an encrypted blob.
	run := 0
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '+' || r == '/' || r == '=' {
			run++
			if run >= 32 {
				return ""
			}
			continue
		}
		run = 0
	}
	return text
}

// classifyChargedWrite separates a definite vendor refusal from an uncertain
// outcome. Anything uncertain must reach the platform as an unknown result so the
// unit is reconciled by an operator instead of being replayed.
func classifyChargedWrite(err error) error {
	var known *contracts.ProcurementFailure
	var refusal *Failure
	var status *StatusError
	switch {
	case errors.As(err, &known):
		return known
	case errors.As(err, &refusal):
		code := "supplier_rejected"
		if isInsufficientBalance(err) {
			// No balance endpoint exists; a funding rejection is the only
			// evidence. It is never retried automatically.
			code = "insufficient_balance"
		}
		return &contracts.ProcurementFailure{
			Stage:          "payment",
			Code:           code,
			SupplierStatus: refusal.Code,
			RequestWritten: true,
			// The vendor answered, so nothing was charged for this attempt; the
			// platform still reconciles the unit by hand.
			SupplierMessage: safeMessage(refusal.Msg),
		}
	case errors.As(err, &status):
		return &contracts.ProcurementFailure{Stage: "payment", Code: "http_rejected", HTTPStatus: status.Status, RequestWritten: true, FirstByte: true}
	case errors.Is(err, ErrConnection):
		return &contracts.ProcurementFailure{Stage: "payment", Code: "timeout", RequestWritten: true, TransportPhase: "response_headers"}
	default:
		return err
	}
}
