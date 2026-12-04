package customer

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	domain "ddyidc/internal/customer/domain"
	"ddyidc/pkg/auth"
	"ddyidc/pkg/cache"
)

// smsCodeStub records what the handler asks the verification service to consume.
type smsCodeStub struct {
	consumed []string
	fail     error
}

func (s *smsCodeStub) ConsumeSMSCode(_ context.Context, mobile, scene, code string) error {
	s.consumed = append(s.consumed, mobile+"|"+scene+"|"+code)
	return s.fail
}

func newSMSLoginRequest(body string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/api/v1/auth/sms/login", bytes.NewBufferString(body))
}

func TestSMSLoginRejectsInvalidMobile(t *testing.T) {
	codes := &smsCodeStub{}
	handler := &authHandler{customers: &authRepositoryStub{}, smsCodes: codes}

	recorder := httptest.NewRecorder()
	handler.smsLogin(recorder, newSMSLoginRequest(`{"mobile":"12345","code":"112233"}`))

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	if len(codes.consumed) != 0 {
		t.Fatalf("verification code consumed for an invalid mobile: %v", codes.consumed)
	}
}

func TestSMSLoginRequiresCode(t *testing.T) {
	codes := &smsCodeStub{}
	handler := &authHandler{customers: &authRepositoryStub{}, smsCodes: codes}

	recorder := httptest.NewRecorder()
	handler.smsLogin(recorder, newSMSLoginRequest(`{"mobile":"13800138000","code":""}`))

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	if len(codes.consumed) != 0 {
		t.Fatalf("verification code consumed without a code: %v", codes.consumed)
	}
}

// The handler must burn the code with the login scene and must never fall back to
// creating an account: an unregistered mobile answers like a wrong code.
func TestSMSLoginConsumesLoginSceneAndDoesNotRegister(t *testing.T) {
	if cache.RDB == nil {
		t.Skip("redis is required for the login rate limiter")
	}
	mobile := "13800138000"
	codes := &smsCodeStub{}
	repository := &authRepositoryStub{phone: "", customer: nil}
	handler := &authHandler{
		customers: repository,
		jwt:       auth.NewManager("access-secret-for-test", "refresh-secret-for-test", 3600, 86400),
		smsCodes:  codes,
	}

	recorder := httptest.NewRecorder()
	handler.smsLogin(recorder, newSMSLoginRequest(`{"mobile":"`+mobile+`","code":"112233"}`))

	if len(codes.consumed) != 1 || codes.consumed[0] != mobile+"|login|112233" {
		t.Fatalf("consumed = %v, want one login-scene consumption", codes.consumed)
	}
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for an unregistered mobile", recorder.Code)
	}
	if repository.created != 0 {
		t.Fatalf("sms login created %d accounts, want 0", repository.created)
	}
}

func TestSMSLoginStopsWhenCodeIsWrong(t *testing.T) {
	if cache.RDB == nil {
		t.Skip("redis is required for the login rate limiter")
	}
	codes := &smsCodeStub{fail: errors.New("验证码错误或已过期")}
	repository := &authRepositoryStub{phone: "13800138000", customer: &domain.Customer{ID: 7, Status: 1}}
	handler := &authHandler{
		customers: repository,
		jwt:       auth.NewManager("access-secret-for-test", "refresh-secret-for-test", 3600, 86400),
		smsCodes:  codes,
	}

	recorder := httptest.NewRecorder()
	handler.smsLogin(recorder, newSMSLoginRequest(`{"mobile":"13800138000","code":"000000"}`))

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", recorder.Code)
	}
	if repository.phoneLookups != 0 {
		t.Fatalf("account looked up %d times before the code was accepted", repository.phoneLookups)
	}
}
