package customer

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	domain "ddyidc/internal/customer/domain"
	"gorm.io/gorm"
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

func TestSMSLoginRejectsInvalidMobile(t *testing.T) {
	codes := &smsCodeStub{}
	handler := &authHandler{customers: &authRepositoryStub{}, smsCodes: codes}
	recorder := httptest.NewRecorder()

	handler.smsLogin(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/auth/sms/login",
		strings.NewReader(`{"mobile":"12345","code":"112233"}`)))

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

	handler.smsLogin(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/auth/sms/login",
		strings.NewReader(`{"mobile":"13800138000","code":""}`)))

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	if len(codes.consumed) != 0 {
		t.Fatalf("verification code consumed without a code: %v", codes.consumed)
	}
}

// A valid code for a mobile that owns no account must answer like a wrong code and
// must never fall back to creating an account.
func TestSMSLoginConsumesLoginSceneAndDoesNotRegister(t *testing.T) {
	codes := &smsCodeStub{}
	repository := &authRepositoryStub{}
	handler := &authHandler{customers: repository, smsCodes: codes}

	_, err := handler.verifySMSCodeAndLoadCustomer(context.Background(), "13800138000", "112233")

	if len(codes.consumed) != 1 || codes.consumed[0] != "13800138000|login|112233" {
		t.Fatalf("consumed = %v, want one login-scene consumption", codes.consumed)
	}
	if !errors.Is(err, errSMSCodeRejected) {
		t.Fatalf("err = %v, want the generic rejection", err)
	}
	if repository.created != 0 {
		t.Fatalf("sms login created %d accounts, want 0", repository.created)
	}
}

// A rejected code must stop before the account lookup: no timing or counter difference
// between a registered and an unregistered mobile.
func TestSMSLoginStopsWhenCodeIsWrong(t *testing.T) {
	codes := &smsCodeStub{fail: errors.New("code mismatch")}
	repository := &authRepositoryStub{phone: "13800138000", customer: &domain.Customer{ID: 7, Status: 1}}
	handler := &authHandler{customers: repository, smsCodes: codes}

	_, err := handler.verifySMSCodeAndLoadCustomer(context.Background(), "13800138000", "000000")

	if !errors.Is(err, errSMSCodeRejected) {
		t.Fatalf("err = %v, want the generic rejection", err)
	}
	if repository.phoneLookups != 0 {
		t.Fatalf("account looked up %d times before the code was accepted", repository.phoneLookups)
	}
	if repository.created != 0 {
		t.Fatalf("sms login created %d accounts, want 0", repository.created)
	}
}

func TestSMSLoginAcceptsRegisteredActiveCustomer(t *testing.T) {
	codes := &smsCodeStub{}
	want := &domain.Customer{ID: 9, Status: 1}
	repository := &authRepositoryStub{phone: "13800138000", customer: want}
	handler := &authHandler{customers: repository, smsCodes: codes}

	got, err := handler.verifySMSCodeAndLoadCustomer(context.Background(), "13800138000", "112233")

	if err != nil {
		t.Fatalf("verifySMSCodeAndLoadCustomer returned error: %v", err)
	}
	if got != want {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestSMSLoginRejectsDisabledCustomer(t *testing.T) {
	codes := &smsCodeStub{}
	repository := &authRepositoryStub{phone: "13800138000", customer: &domain.Customer{ID: 9, Status: 0}}
	handler := &authHandler{customers: repository, smsCodes: codes}

	_, err := handler.verifySMSCodeAndLoadCustomer(context.Background(), "13800138000", "112233")

	if !errors.Is(err, errSMSCodeRejected) {
		t.Fatalf("err = %v, want the generic rejection for a disabled account", err)
	}
}

func TestSMSLoginReportsMissingVerificationService(t *testing.T) {
	handler := &authHandler{customers: &authRepositoryStub{}}

	_, err := handler.verifySMSCodeAndLoadCustomer(context.Background(), "13800138000", "112233")

	if !errors.Is(err, errVerificationUnavailable) {
		t.Fatalf("err = %v, want errVerificationUnavailable", err)
	}
}

func TestSMSLoginPropagatesLookupFailure(t *testing.T) {
	repository := &failingLookup{err: gorm.ErrInvalidDB}
	handler := &authHandler{customers: repository, smsCodes: &smsCodeStub{}}

	_, err := handler.verifySMSCodeAndLoadCustomer(context.Background(), "13800138000", "112233")

	if !errors.Is(err, gorm.ErrInvalidDB) {
		t.Fatalf("err = %v, want the lookup failure", err)
	}
}

// failingLookup fails before reaching the shared stub, so the handler can be checked
// for a 500 rather than a rejection.
type failingLookup struct {
	authRepositoryStub
	err error
}

func (f *failingLookup) FindByPhone(context.Context, string) (*domain.Customer, error) {
	return nil, f.err
}
