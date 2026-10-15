package auth_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"web-music-player/internal/auth"
)

func independentStores(t *testing.T, f *authFixture, count int) []*auth.Store {
	t.Helper()
	stores := make([]*auth.Store, 0, count)
	for i := 0; i < count; i++ {
		db := openAuthDB(t, f.path)
		store, err := auth.NewStore(context.Background(), db, f.clock.now, &faultEntropy{remaining: -1})
		if err != nil {
			t.Fatal(err)
		}
		stores = append(stores, store)
	}
	return stores
}

type credentialResult struct {
	credentials auth.Credentials
	err         error
}

func compete(stores []*auth.Store, operation func(*auth.Store) (auth.Credentials, error)) []credentialResult {
	start := make(chan struct{})
	results := make(chan credentialResult, len(stores))
	var ready sync.WaitGroup
	ready.Add(len(stores))
	for _, store := range stores {
		go func() {
			ready.Done()
			<-start
			credentials, err := operation(store)
			results <- credentialResult{credentials: credentials, err: err}
		}()
	}
	ready.Wait()
	close(start)
	collected := make([]credentialResult, 0, len(stores))
	for range stores {
		collected = append(collected, <-results)
	}
	return collected
}

func TestConcurrentRedemptionAcrossIndependentConnectionsHasOneWinner(t *testing.T) {
	f := newAuthFixture(t)
	code := issue(t, f, auth.Playback|auth.Directories)
	stores := independentStores(t, f, 8)
	results := compete(stores, func(store *auth.Store) (auth.Credentials, error) {
		return store.Redeem(context.Background(), store.InstanceID(), code.Code, "Concurrent client")
	})
	winners := 0
	for _, result := range results {
		if result.err == nil {
			winners++
			requireAccess(t, f.store, result.credentials)
		} else {
			requireCredentialError(t, result.credentials, result.err, auth.ErrInvalidCredential)
		}
	}
	if winners != 1 {
		t.Fatalf("concurrent redemptions produced %d winners", winners)
	}
	for _, table := range []string{"auth_clients", "auth_sessions", "auth_access_tokens", "auth_refresh_credentials"} {
		if n := scalar(t, f.db, "SELECT count(*) FROM "+table); n != 1 {
			t.Fatalf("%s contains %d rows, want one atomic registration", table, n)
		}
	}
	if n := scalar(t, f.db, "SELECT count(*) FROM auth_pairing_codes WHERE consumed_at IS NOT NULL"); n != 1 {
		t.Fatal("winner did not atomically consume code")
	}
}

func TestConcurrentRotationAcrossIndependentConnectionsHasOneWinner(t *testing.T) {
	f := newAuthFixture(t)
	original := register(t, f, auth.Playback)
	stores := independentStores(t, f, 8)
	results := compete(stores, func(store *auth.Store) (auth.Credentials, error) {
		return store.Refresh(context.Background(), original.RefreshToken)
	})
	winners := 0
	for _, result := range results {
		if result.err == nil {
			winners++
			requireAccess(t, f.store, result.credentials)
			if result.credentials.RefreshToken == original.RefreshToken {
				t.Fatal("winner did not rotate refresh")
			}
		} else {
			requireCredentialError(t, result.credentials, result.err, auth.ErrRefreshConflict)
		}
	}
	if winners != 1 {
		t.Fatalf("concurrent rotations produced %d winners", winners)
	}
	requireAccess(t, f.store, original)
	if n := scalar(t, f.db, "SELECT count(*) FROM auth_refresh_credentials WHERE used_at IS NULL"); n != 1 {
		t.Fatal("rotation did not leave exactly one current credential")
	}
	if n := scalar(t, f.db, "SELECT count(*) FROM auth_refresh_credentials WHERE used_at IS NOT NULL"); n != 1 {
		t.Fatal("rotation lost or duplicated spent credential tombstone")
	}
	if n := scalar(t, f.db, "SELECT refresh_count FROM auth_sessions"); n != 1 {
		t.Fatal("losing refresh attempts changed the persisted rate counter")
	}
}

func requireNoRegistration(t *testing.T, f *authFixture, code auth.PairingCode) {
	t.Helper()
	for _, table := range []string{"auth_clients", "auth_sessions", "auth_access_tokens", "auth_refresh_credentials"} {
		if n := scalar(t, f.db, "SELECT count(*) FROM "+table); n != 0 {
			t.Fatalf("failed registration left %d rows in %s", n, table)
		}
	}
	if n := scalar(t, f.db, "SELECT count(*) FROM auth_pairing_codes WHERE consumed_at IS NOT NULL OR failed_attempts != 0"); n != 0 {
		t.Fatal("failed registration consumed or damaged pairing code")
	}
	if n := scalar(t, f.db, "SELECT count(*) FROM auth_pairing_codes WHERE id = ?", code.ID); n != 1 {
		t.Fatal("failed registration lost pairing code")
	}
}

func TestIssuanceEntropyFailureLeavesNoCode(t *testing.T) {
	for _, budget := range []int{0, 8, 16, 24} {
		t.Run(fmt.Sprintf("after_%d_bytes", budget), func(t *testing.T) {
			f := newAuthFixture(t)
			f.entropy.budget(budget)
			code, err := f.store.IssueCode(context.Background(), auth.Playback)
			if !errors.Is(err, io.ErrUnexpectedEOF) || code != (auth.PairingCode{}) {
				t.Fatalf("entropy failure did not abort issuance without output: %v", err)
			}
			if n := scalar(t, f.db, "SELECT count(*) FROM auth_pairing_codes"); n != 0 {
				t.Fatal("entropy failure persisted a code")
			}
			f.entropy.budget(-1)
			requireAccess(t, f.store, register(t, f, auth.Playback))
		})
	}
}

func TestRedemptionEntropyFailureRollsBackClientSessionAndConsumption(t *testing.T) {
	// client ID, session ID, access token, refresh token: 16+16+32+32 bytes.
	for _, budget := range []int{0, 16, 32, 64, 80} {
		t.Run(fmt.Sprintf("after_%d_bytes", budget), func(t *testing.T) {
			f := newAuthFixture(t)
			code := issue(t, f, auth.Playback)
			f.entropy.budget(budget)
			got, err := f.store.Redeem(context.Background(), f.store.InstanceID(), code.Code, "Entropy failure")
			requireCredentialError(t, got, err, io.ErrUnexpectedEOF)
			requireNoRegistration(t, f, code)
			f.entropy.budget(-1)
			f.restart(t)
			requireAccess(t, f.store, redeem(t, f, code))
		})
	}
}

// Triggers inject a real SQLite error at precise write boundaries, including
// after secrets and rows have been generated. They exist only in this temp DB.
func installFailure(t *testing.T, db *sql.DB, event string) {
	t.Helper()
	execSQL(t, db, "CREATE TRIGGER auth_test_failure BEFORE "+event+" BEGIN SELECT RAISE(ABORT, 'injected auth storage failure'); END")
}

func removeFailure(t *testing.T, db *sql.DB) {
	t.Helper()
	execSQL(t, db, "DROP TRIGGER auth_test_failure")
}

func requireStorageFailure(t *testing.T, got auth.Credentials, err error) {
	t.Helper()
	if err == nil || errors.Is(err, auth.ErrInvalidCredential) || errors.Is(err, auth.ErrRefreshConflict) || errors.Is(err, auth.ErrRateLimited) {
		t.Fatalf("injected storage fault was hidden as success/credential rejection: %v", err)
	}
	if got != (auth.Credentials{}) {
		t.Fatal("storage failure returned uncommitted credentials")
	}
}

func TestSQLFailureDuringIssuanceLeavesNoCode(t *testing.T) {
	f := newAuthFixture(t)
	installFailure(t, f.db, "INSERT ON auth_pairing_codes")
	code, err := f.store.IssueCode(context.Background(), auth.Playback)
	if err == nil || code != (auth.PairingCode{}) {
		t.Fatalf("failed code insert returned output: %v", err)
	}
	if n := scalar(t, f.db, "SELECT count(*) FROM auth_pairing_codes"); n != 0 {
		t.Fatal("failed insert persisted a code")
	}
	removeFailure(t, f.db)
	requireAccess(t, f.store, register(t, f, auth.Playback))
}

func TestSQLFailureDuringRedemptionRollsBackAllWrites(t *testing.T) {
	for _, event := range []string{"INSERT ON auth_clients", "INSERT ON auth_sessions", "INSERT ON auth_access_tokens", "INSERT ON auth_refresh_credentials", "UPDATE OF consumed_at ON auth_pairing_codes"} {
		t.Run(event, func(t *testing.T) {
			f := newAuthFixture(t)
			code := issue(t, f, auth.Playback)
			installFailure(t, f.db, event)
			got, err := f.store.Redeem(context.Background(), f.store.InstanceID(), code.Code, "SQL failure")
			requireStorageFailure(t, got, err)
			requireNoRegistration(t, f, code)
			removeFailure(t, f.db)
			f.restart(t)
			requireAccess(t, f.store, redeem(t, f, code))
		})
	}
}

type rotationSnapshot struct {
	lastUsed, window, count, access, refresh, spent int64
}

func snapshotRotation(t *testing.T, f *authFixture) rotationSnapshot {
	t.Helper()
	return rotationSnapshot{
		lastUsed: scalar(t, f.db, "SELECT last_used_at FROM auth_sessions"),
		window:   scalar(t, f.db, "SELECT refresh_window FROM auth_sessions"),
		count:    scalar(t, f.db, "SELECT refresh_count FROM auth_sessions"),
		access:   scalar(t, f.db, "SELECT count(*) FROM auth_access_tokens"),
		refresh:  scalar(t, f.db, "SELECT count(*) FROM auth_refresh_credentials"),
		spent:    scalar(t, f.db, "SELECT count(*) FROM auth_refresh_credentials WHERE used_at IS NOT NULL"),
	}
}

func requireRotationUnchanged(t *testing.T, f *authFixture, original auth.Credentials, before rotationSnapshot) {
	t.Helper()
	if snapshotRotation(t, f) != before {
		t.Fatal("failed rotation partially changed tokens, session clocks, rate counters, or tombstones")
	}
	if _, err := f.store.RefreshCSRF(context.Background(), original.RefreshToken); err != nil {
		t.Fatal("failed rotation consumed original refresh credential:", err)
	}
}

func TestRotationEntropyFailureRollsBackConsumptionAndSessionCounters(t *testing.T) {
	for _, budget := range []int{0, 16, 32, 48} {
		t.Run(fmt.Sprintf("after_%d_bytes", budget), func(t *testing.T) {
			f := newAuthFixture(t)
			original := register(t, f, auth.Playback)
			before := snapshotRotation(t, f)
			f.clock.advance(61 * time.Second)
			f.entropy.budget(budget)
			got, err := f.store.Refresh(context.Background(), original.RefreshToken)
			requireCredentialError(t, got, err, io.ErrUnexpectedEOF)
			requireRotationUnchanged(t, f, original, before)
			requireAccess(t, f.store, original)
			f.entropy.budget(-1)
			f.restart(t)
			rotated, err := f.store.Refresh(context.Background(), original.RefreshToken)
			if err != nil {
				t.Fatal("rolled-back refresh could not be retried:", err)
			}
			requireAccess(t, f.store, rotated)
		})
	}
}

func TestRotationSQLFailureRollsBackConsumptionPruningAndSessionCounters(t *testing.T) {
	for _, event := range []string{"UPDATE OF used_at ON auth_refresh_credentials", "UPDATE OF last_used_at ON auth_sessions", "DELETE ON auth_access_tokens", "INSERT ON auth_access_tokens", "INSERT ON auth_refresh_credentials"} {
		t.Run(event, func(t *testing.T) {
			f := newAuthFixture(t)
			original := register(t, f, auth.Playback)
			before := snapshotRotation(t, f)
			// The old access token is expired, so pruning actually executes a DELETE.
			f.clock.advance(5 * time.Minute)
			installFailure(t, f.db, event)
			got, err := f.store.Refresh(context.Background(), original.RefreshToken)
			requireStorageFailure(t, got, err)
			requireRotationUnchanged(t, f, original, before)
			removeFailure(t, f.db)
			f.restart(t)
			rotated, err := f.store.Refresh(context.Background(), original.RefreshToken)
			if err != nil {
				t.Fatal("rolled-back refresh could not be retried:", err)
			}
			requireAccess(t, f.store, rotated)
			if n := scalar(t, f.db, "SELECT count(*) FROM auth_access_tokens"); n != 1 {
				t.Fatal("successful retry failed to prune expired access")
			}
			if n := scalar(t, f.db, "SELECT count(*) FROM auth_refresh_credentials"); n != 2 {
				t.Fatal("successful retry lost spent refresh tombstone")
			}
		})
	}
}

func TestCanceledContextWhileDatabaseLockedRestoresTimeoutAndCommitsNothing(t *testing.T) {
	for _, operation := range []string{"issue", "redeem", "refresh"} {
		t.Run(operation, func(t *testing.T) {
			f := newAuthFixture(t)
			code := issue(t, f, auth.Playback)
			original := register(t, f, auth.Playback)
			before := snapshotRotation(t, f)
			// The store uses one pooled connection, making restoration observable.
			execSQL(t, f.db, "PRAGMA busy_timeout = 2345")
			lockerDB := openAuthDB(t, f.path)
			locker, err := lockerDB.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer locker.Close()
			if _, err := locker.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
				t.Fatal(err)
			}
			defer locker.ExecContext(context.Background(), "ROLLBACK")
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
			defer cancel()
			start := time.Now()
			var operationErr error
			switch operation {
			case "issue":
				got, err := f.store.IssueCode(ctx, auth.Playback)
				operationErr = err
				if got != (auth.PairingCode{}) {
					t.Fatal("canceled issuance returned code")
				}
			case "redeem":
				got, err := f.store.Redeem(ctx, f.store.InstanceID(), code.Code, "Canceled")
				operationErr = err
				if got != (auth.Credentials{}) {
					t.Fatal("canceled redemption returned credentials")
				}
			case "refresh":
				got, err := f.store.Refresh(ctx, original.RefreshToken)
				operationErr = err
				if got != (auth.Credentials{}) {
					t.Fatal("canceled refresh returned credentials")
				}
			}
			if !errors.Is(operationErr, context.DeadlineExceeded) {
				t.Fatalf("locked operation did not honor cancellation: %v", operationErr)
			}
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Fatalf("cancellation waited for busy timeout: %v", elapsed)
			}
			if timeout := scalar(t, f.db, "PRAGMA busy_timeout"); timeout != 2345 {
				t.Fatalf("pooled connection busy timeout = %d, want original 2345", timeout)
			}
			if _, err := locker.ExecContext(context.Background(), "ROLLBACK"); err != nil {
				t.Fatal(err)
			}
			if snapshotRotation(t, f) != before || scalar(t, f.db, "SELECT count(*) FROM auth_clients") != 1 || scalar(t, f.db, "SELECT count(*) FROM auth_pairing_codes") != 2 {
				t.Fatal("canceled operation committed partial state")
			}
			requireAccess(t, f.store, original)
			requireAccess(t, f.store, redeem(t, f, code))
			if _, err := f.store.Refresh(context.Background(), original.RefreshToken); err != nil {
				t.Fatal("connection was not reusable after canceled transaction:", err)
			}
			if timeout := scalar(t, f.db, "PRAGMA busy_timeout"); timeout != 2345 {
				t.Fatal("successful write failed to restore original busy timeout")
			}
		})
	}
}
