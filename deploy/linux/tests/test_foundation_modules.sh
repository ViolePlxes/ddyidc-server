#!/usr/bin/env bash
set -euo pipefail
umask 077
root=$(mktemp -d /tmp/ddyidc-foundation-XXXXXXXX)
pid=''
cleanup() {
  if [[ -n "$pid" ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
  # Keep initialization/error evidence on failure; no application data touched.
  echo "isolated_mysql_evidence=$root"
}
trap cleanup EXIT
mkdir "$root/data" "$root/files"
/usr/sbin/mysqld --no-defaults --initialize-insecure --datadir="$root/data" --log-error="$root/initialize.log"
/usr/sbin/mysqld --no-defaults --datadir="$root/data" --socket="$root/mysql.sock" --pid-file="$root/mysql.pid" --skip-networking --mysqlx=OFF --secure-file-priv="$root/files" --log-error="$root/mysql.log" &
pid=$!
for n in $(seq 1 60); do
  if mysqladmin --no-defaults --socket="$root/mysql.sock" -uroot ping >/dev/null 2>&1; then break; fi
  sleep 1
done
mysqladmin --no-defaults --socket="$root/mysql.sock" -uroot ping >/dev/null
export FOUNDATION_MYSQL_SOCKET="$root/mysql.sock"
go test -race -v . -run '^TestOfflineMigrationMySQL$' -count=1

# Independent billing records and legacy backfill, before module fixture writes.
go test -race -v ./internal/billing/service ./internal/billing/handler -run '^TestInvoice' -count=1

go test -race -v ./internal/groupbuy -run '^(TestDurableGroupMySQL|TestIntegrationLifecycle|TestCertificationGateRealDatabase)$' -count=1

go test -race -v ./internal/points -run '^TestPointsIntegration$' -count=1
go test -race -v ./internal/product/repository -run '^TestMoveGroupMySQL$' -count=1
go test -race -v ./internal/marketplace -run '^(TestBalanceEngineLifecycle|TestPushMarketRealDatabase|TestCertificationGateRealDatabase)$' -count=1
go test -race -v ./internal/update -run '^TestRedisGlobalLock$' -count=1

go test -race -v ./internal/videobind -run '^TestRealDatabaseVideoEvents$' -count=1
go test -race -v ./internal/certification -run '^TestAlipayLocalDatabase$' -count=1
go test -race -v ./internal/upstream/service -run '^(TestCatalogReplacementMySQL|TestCatalogMultiNodeMySQL|TestProductDisconnectHistoryMySQL|TestComparisonCatalogAndConnectMySQL)$' -count=1

go test -race -v ./internal/cdnsell -run '^TestPaidFulfillmentMySQL$' -count=1

go test -race -v ./internal/adminread -run "^TestBalancePermissionsMySQL$" -count=1
go test -race -v ./internal/billing/withdrawal -count=1
go test -race -v ./internal/billing/balance -run "^TestReviewedRefundRequiresApprovalAndFrozenCalculationMySQL$" -count=1
go test -race -v ./internal/instance/service -run "^TestMachineRefund(DecisionsAndSupplierConfirmation|PendingDirectRace)MySQL$" -count=3

# Refund-list estimates use the same business-zone application cutoff as the locked review.
go test -race -v ./internal/admintodo ./internal/payment/repository/refundworkflow -run "^(TestRefundListDailyAmountMySQL|TestResolvePurchasedPeriodMySQL|TestMachineRefundWaitsForUnverifiedRenewalMySQL|TestRefundUsesPurchasedPeriodDespiteLaterRenewalMySQL)$" -count=1
TZ=Asia/Shanghai FOUNDATION_MYSQL_LOCAL_TIME=1 go test -race -v ./internal/admintodo ./internal/payment/repository/refundworkflow -run "^(TestRefundListDailyAmountMySQL|TestResolvePurchasedPeriodMySQL|TestMachineRefundWaitsForUnverifiedRenewalMySQL|TestRefundUsesPurchasedPeriodDespiteLaterRenewalMySQL)$" -count=1

# Customer ledger and transaction invariants, before any production guard fixture.
go test -race -v ./internal/billing/balance -run "^(TestLedger.*MySQL|TestStatementSnapshotAndProjectionMySQL|TestStatementMissingAccountVisibilityMySQL)$" -count=1
go test -race -v ./internal/customer/handler -run "^TestBalanceStatementHTTPMySQL$" -count=1
go test -race -v ./internal/payment/repository -run "^(TestVerifiedRechargeIntegrityReviewMySQL|TestExternalPaymentLedgerMySQL)$" -count=1

# Real external receipts and direct-purchase ledger pairs use isolated MySQL only.
go test -race -v ./internal/adminread -run "^TestExternalReceiptTotalsMySQL$" -count=1

TZ=Asia/Shanghai FOUNDATION_MYSQL_LOCAL_TIME=1 go test -race -v ./internal/billing/balance -run "^TestLedgerTimeAndFreezeMySQL$" -count=1

# Production guard must accept registered upgrade/coupon accounting totals.
go test -race -v ./internal/billing/balance -run "^TestBalanceGuardMySQL$" -count=1
go test -race -v ./internal/instance/service -run "^TestUpgradePaidDeliveryAndUnknownOutcomeMySQL$" -count=1
go test -race -v ./internal/promocoupon -run "^TestPromoCouponsMySQL$" -count=1
