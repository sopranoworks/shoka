package userstore

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sopranoworks/shoka/pkg/internal/boltsweep"
	"sort"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/sopranoworks/shoka/pkg/authz"
)

// newHandleBytes returns 32 random bytes for an opaque WebAuthn user handle.
func newHandleBytes() ([]byte, error) {
	h := make([]byte, 32)
	if _, err := rand.Read(h); err != nil {
		return nil, fmt.Errorf("userstore: generate handle: %w", err)
	}
	return h, nil
}

// ErrInvalidInvite is returned by RedeemInvite when the code is unknown, already
// used, or expired.
var ErrInvalidInvite = errors.New("userstore: invalid or expired invite")

// --- user administration (B-28 stage 3) -------------------------------------

// UserInfo is the no-secret view of a user for the management screen.
type UserInfo struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Scope       string `json:"scope"`
	// ScopeError is authz.Parse's error for a stored scope outside the grammar; "" otherwise.
	ScopeError string `json:"scope_error,omitempty"`
	Disabled   bool   `json:"disabled"`
}

// ListUsers returns every user as a no-secret UserInfo (never the password hash,
// TOTP secret, or credentials), sorted by email for a stable admin list.
func (s *Store) ListUsers() ([]UserInfo, error) {
	var out []UserInfo
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(usersBucket)).ForEach(func(_, v []byte) error {
			var rec UserRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return fmt.Errorf("userstore: decode user: %w", err)
			}
			info := UserInfo{Email: rec.Email, DisplayName: rec.DisplayName, Scope: rec.Scope, Disabled: rec.Disabled}
			if err := authz.Validate(rec.Scope); err != nil {
				info.ScopeError = err.Error()
			}
			out = append(out, info)
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Email < out[j].Email })
	return out, nil
}

// UpdateUserScope sets a user's authorization scope (the admin-only permission
// edit). Returns ErrNotFound if the user does not exist.
func (s *Store) UpdateUserScope(email, scope string) error {
	if err := authz.Validate(scope); err != nil {
		return err
	}
	key := normalizeEmail(email)
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(usersBucket))
		v := b.Get([]byte(key))
		if v == nil {
			return ErrNotFound
		}
		var rec UserRecord
		if err := json.Unmarshal(v, &rec); err != nil {
			return fmt.Errorf("userstore: decode user: %w", err)
		}
		rec.Scope = scope
		rec.UpdatedAt = time.Now()
		val, err := json.Marshal(&rec)
		if err != nil {
			return fmt.Errorf("userstore: encode user: %w", err)
		}
		return b.Put([]byte(key), val)
	})
}

// RemoveUser deletes a user and revokes any sessions bound to that email (so a
// removed user is logged out everywhere). Returns ErrNotFound if unknown. The caller
// MUST refuse a self-removal before calling this (the management UI omits self; the
// server self-guard lives at the call site, which knows the acting principal).
func (s *Store) RemoveUser(email string) error {
	key := normalizeEmail(email)
	return s.changeUser(key, func(tx *bolt.Tx) (endSessions bool, err error) {
		ub := tx.Bucket([]byte(usersBucket))
		if ub.Get([]byte(key)) == nil {
			return false, ErrNotFound
		}
		return true, ub.Delete([]byte(key))
	})
}

// SetUserDisabled sets a user's Disabled flag (the admin-only enable/disable). When
// disabling, it ALSO drops that user's live sessions in the same transaction — a
// disabled user is locked out immediately (the OAuth/MCP token revocation is a
// cross-store call wired at the handler layer, since oauthstore is separate). Returns
// ErrNotFound if the user does not exist. The caller MUST refuse a self-disable before
// calling this (the server self-guard lives at the call site, which knows the acting
// principal).
func (s *Store) SetUserDisabled(email string, disabled bool) error {
	key := normalizeEmail(email)
	return s.changeUser(key, func(tx *bolt.Tx) (endSessions bool, err error) {
		b := tx.Bucket([]byte(usersBucket))
		v := b.Get([]byte(key))
		if v == nil {
			return false, ErrNotFound
		}
		var rec UserRecord
		if err := json.Unmarshal(v, &rec); err != nil {
			return false, fmt.Errorf("userstore: decode user: %w", err)
		}
		rec.Disabled = disabled
		rec.UpdatedAt = time.Now()
		val, err := json.Marshal(&rec)
		if err != nil {
			return false, fmt.Errorf("userstore: encode user: %w", err)
		}
		if err := b.Put([]byte(key), val); err != nil {
			return false, err
		}
		return disabled, nil
	})
}

// SetUserPassword overwrites a user's password hash and, in the SAME transaction,
// drops every live session bound to that user — forcing a re-login with the new
// password. The caller supplies the already-hashed PHC string (argon2id), keeping the
// store policy-agnostic (HashPassword/ValidatePassword live at the call site). Returns
// ErrNotFound if the user does not exist. This is the shared primitive behind BOTH the
// admin reset ws op (case 1) and the operator-local startup-flag reset (case 2). The
// caller is responsible for any cross-store cleanup (OAuth token revocation) since
// oauthstore is separate.
func (s *Store) SetUserPassword(email, passwordHash string) error {
	key := normalizeEmail(email)
	return s.changeUser(key, func(tx *bolt.Tx) (endSessions bool, err error) {
		b := tx.Bucket([]byte(usersBucket))
		v := b.Get([]byte(key))
		if v == nil {
			return false, ErrNotFound
		}
		var rec UserRecord
		if err := json.Unmarshal(v, &rec); err != nil {
			return false, fmt.Errorf("userstore: decode user: %w", err)
		}
		rec.PasswordHash = passwordHash
		rec.UpdatedAt = time.Now()
		val, err := json.Marshal(&rec)
		if err != nil {
			return false, fmt.Errorf("userstore: encode user: %w", err)
		}
		if err := b.Put([]byte(key), val); err != nil {
			return false, err
		}
		return true, nil
	})
}

// ClearTOTP removes a user's enrolled TOTP secret (the operator-local "lost my
// authenticator" recovery) and drops their live sessions in the SAME transaction, so
// the next login proceeds on the password floor alone. Returns ErrNotFound if unknown.
// Idempotent: clearing an already-unenrolled user is a no-op write.
func (s *Store) ClearTOTP(email string) error {
	key := normalizeEmail(email)
	return s.changeUser(key, func(tx *bolt.Tx) (endSessions bool, err error) {
		b := tx.Bucket([]byte(usersBucket))
		v := b.Get([]byte(key))
		if v == nil {
			return false, ErrNotFound
		}
		var rec UserRecord
		if err := json.Unmarshal(v, &rec); err != nil {
			return false, fmt.Errorf("userstore: decode user: %w", err)
		}
		rec.TOTPSecretEnc = nil
		rec.UpdatedAt = time.Now()
		val, err := json.Marshal(&rec)
		if err != nil {
			return false, fmt.Errorf("userstore: encode user: %w", err)
		}
		if err := b.Put([]byte(key), val); err != nil {
			return false, err
		}
		return true, nil
	})
}

// changeUser makes a change to a user and, where the change says so, ends every session bound
// to the (already-normalized) email key in the same transaction. The sessions are found before
// the writer is taken, with what is made meanwhile noted, so that the writer is held for this
// user's sessions and not for a look over everyone's.
func (s *Store) changeUser(emailKey string, change func(tx *bolt.Tx) (endSessions bool, err error)) error {
	made := s.madeSessions.Watch()
	defer made.End()
	found, err := boltsweep.Find(s.db, sessionsBucket, func(_, v []byte) (bool, error) {
		return sessionOf(v, emailKey), nil
	})
	if err != nil {
		return err
	}
	if s.looked != nil {
		s.looked()
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		end, err := change(tx)
		if err != nil || !end {
			return err
		}
		sb := tx.Bucket([]byte(sessionsBucket))
		for _, id := range made.With(found) {
			if v := sb.Get([]byte(id)); v != nil && sessionOf(v, emailKey) {
				if err := sb.Delete([]byte(id)); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// sessionOf says whether a session record is the user's. One that cannot be read is nobody's.
func sessionOf(v []byte, emailKey string) bool {
	var sess SessionRecord
	return json.Unmarshal(v, &sess) == nil && sess.Email == emailKey
}

// RewriteScopes applies fn to every user's scope AND every pending invite's scope,
// rewriting any record whose scope fn changes — the cascade cleanup after a namespace/
// project delete (B-28 ns/proj management). fn is a pure scope→scope transform (the
// authz prune helpers); the store stays grammar-agnostic (it treats Scope as opaque). It
// returns the number of records changed (users + invites).
//
// Each record is rewritten in a transaction of its own (boltsweep.Each): the store's one writer
// is never held over every account. The invites are done first, so that an account made from
// an invite meanwhile is made from the new scope or is there when the accounts are looked at.
// A failure leaves the records already rewritten as they are and is returned with their
// number; doing it again finishes it.
func (s *Store) RewriteScopes(fn func(scope string) string) (int, error) {
	invites, err := boltsweep.Each(s.db, invitesBucket,
		func(_, v []byte) (bool, error) {
			var rec InviteRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return false, fmt.Errorf("userstore: decode invite: %w", err)
			}
			return fn(rec.Scope) != rec.Scope, nil
		},
		func(tx *bolt.Tx, k, v []byte) (bool, error) {
			var rec InviteRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return false, fmt.Errorf("userstore: decode invite: %w", err)
			}
			ns := fn(rec.Scope)
			if ns == rec.Scope {
				return false, nil
			}
			rec.Scope = ns
			val, err := json.Marshal(&rec)
			if err != nil {
				return false, fmt.Errorf("userstore: encode invite: %w", err)
			}
			return true, tx.Bucket([]byte(invitesBucket)).Put(k, val)
		})
	if err != nil {
		return invites, err
	}
	users, err := boltsweep.Each(s.db, usersBucket,
		func(_, v []byte) (bool, error) {
			var rec UserRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return false, fmt.Errorf("userstore: decode user: %w", err)
			}
			return fn(rec.Scope) != rec.Scope, nil
		},
		func(tx *bolt.Tx, k, v []byte) (bool, error) {
			var rec UserRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return false, fmt.Errorf("userstore: decode user: %w", err)
			}
			ns := fn(rec.Scope)
			if ns == rec.Scope {
				return false, nil
			}
			rec.Scope = ns
			rec.UpdatedAt = time.Now()
			val, err := json.Marshal(&rec)
			if err != nil {
				return false, fmt.Errorf("userstore: encode user: %w", err)
			}
			return true, tx.Bucket([]byte(usersBucket)).Put(k, val)
		})
	return invites + users, err
}

// --- invites (B-28 stage 3) --------------------------------------------------

// InviteRecord is one outstanding invitation: a hash of the single-use code (the
// code itself is shown once at creation and never stored), the invited email, the
// scope the redeemed account will receive, an expiry, and a used flag.
type InviteRecord struct {
	CodeHash  string    `json:"code_hash"` // hex sha256 of the code = the bucket key
	Email     string    `json:"email"`
	Scope     string    `json:"scope"`
	Expiry    time.Time `json:"expiry"`
	Used      bool      `json:"used"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// InviteInfo is the no-secret listing view (carries the code hash as the handle the
// admin revokes by, never the code).
type InviteInfo struct {
	CodeHash  string    `json:"code_hash"`
	Email     string    `json:"email"`
	Scope     string    `json:"scope"`
	Expiry    time.Time `json:"expiry"`
	Used      bool      `json:"used"`
	CreatedAt time.Time `json:"created_at"`
}

func hashCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// CreateInvite mints a single-use, time-limited invite for email at scope, returning
// the plaintext code (shown ONCE to the admin to convey out-of-band) and the stored
// record. Only the code's hash is persisted.
func (s *Store) CreateInvite(email, scope, createdBy string, now time.Time, ttl time.Duration) (code string, rec InviteRecord, err error) {
	if err := authz.Validate(scope); err != nil {
		return "", InviteRecord{}, err
	}
	code, err = NewHandle()
	if err != nil {
		return "", InviteRecord{}, err
	}
	rec = InviteRecord{
		CodeHash:  hashCode(code),
		Email:     normalizeEmail(email),
		Scope:     scope,
		Expiry:    now.Add(ttl),
		CreatedBy: normalizeEmail(createdBy),
		CreatedAt: now,
	}
	val, merr := json.Marshal(&rec)
	if merr != nil {
		return "", InviteRecord{}, fmt.Errorf("userstore: encode invite: %w", merr)
	}
	if err := s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(invitesBucket)).Put([]byte(rec.CodeHash), val)
	}); err != nil {
		return "", InviteRecord{}, err
	}
	return code, rec, nil
}

// ListInvites returns all invite records as no-secret InviteInfo, newest first.
func (s *Store) ListInvites() ([]InviteInfo, error) {
	var out []InviteInfo
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(invitesBucket)).ForEach(func(_, v []byte) error {
			var rec InviteRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return fmt.Errorf("userstore: decode invite: %w", err)
			}
			out = append(out, InviteInfo{
				CodeHash: rec.CodeHash, Email: rec.Email, Scope: rec.Scope,
				Expiry: rec.Expiry, Used: rec.Used, CreatedAt: rec.CreatedAt,
			})
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// InviteByCode resolves a plaintext code to its no-secret InviteInfo WITHOUT
// consuming it — for the redeem screen to show the invitee their fixed email/scope.
// Returns ErrInvalidInvite if unknown, used, or expired.
func (s *Store) InviteByCode(code string, now time.Time) (InviteInfo, error) {
	ch := hashCode(code)
	var rec InviteRecord
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket([]byte(invitesBucket)).Get([]byte(ch))
		if raw == nil {
			return ErrInvalidInvite
		}
		return json.Unmarshal(raw, &rec)
	})
	if err != nil {
		return InviteInfo{}, err
	}
	if rec.Used || now.After(rec.Expiry) {
		return InviteInfo{}, ErrInvalidInvite
	}
	return InviteInfo{
		CodeHash: rec.CodeHash, Email: rec.Email, Scope: rec.Scope,
		Expiry: rec.Expiry, Used: rec.Used, CreatedAt: rec.CreatedAt,
	}, nil
}

// RevokeInvite deletes an outstanding invite by its code hash. Idempotent.
func (s *Store) RevokeInvite(codeHash string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(invitesBucket)).Delete([]byte(codeHash))
	})
}

// RedeemInvite atomically consumes a valid invite and creates the invitee's account.
// In one transaction it: looks up the invite by hash(code); rejects unknown / used /
// expired (ErrInvalidInvite); fills rec.Email and rec.Scope FROM the invite (the
// invitee cannot choose either); refuses if the email is already registered
// (ErrExists); writes the user; marks the invite used. The caller supplies rec with
// the credentials it collected (password hash, optional sealed TOTP); WebAuthn
// credentials are added afterward via the authenticated enrolment path (as in
// first-run). Single-use is guaranteed by the in-tx used-flag flip.
func (s *Store) RedeemInvite(code string, now time.Time, rec *UserRecord) error {
	ch := hashCode(code)
	if len(rec.Handle) == 0 {
		h, err := newHandleBytes()
		if err != nil {
			return err
		}
		rec.Handle = h
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		ib := tx.Bucket([]byte(invitesBucket))
		raw := ib.Get([]byte(ch))
		if raw == nil {
			return ErrInvalidInvite
		}
		var inv InviteRecord
		if err := json.Unmarshal(raw, &inv); err != nil {
			return fmt.Errorf("userstore: decode invite: %w", err)
		}
		if inv.Used || now.After(inv.Expiry) {
			return ErrInvalidInvite
		}
		ub := tx.Bucket([]byte(usersBucket))
		rec.Email = inv.Email
		rec.Scope = inv.Scope
		if ub.Get([]byte(rec.Email)) != nil {
			return ErrExists
		}
		if rec.CreatedAt.IsZero() {
			rec.CreatedAt = now
		}
		rec.UpdatedAt = now
		uval, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("userstore: encode user: %w", err)
		}
		if err := ub.Put([]byte(rec.Email), uval); err != nil {
			return err
		}
		inv.Used = true
		ival, err := json.Marshal(&inv)
		if err != nil {
			return fmt.Errorf("userstore: encode invite: %w", err)
		}
		return ib.Put([]byte(ch), ival)
	})
}
