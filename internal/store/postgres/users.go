package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/gocov/gocov/internal/store"
)

func (s *Store) SetUserMemberships(ctx context.Context, userID int64, memberships []store.Membership) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	// Drop memberships the forge no longer reports. An empty set matches
	// every row (<> ALL of nothing is true), clearing the user entirely.
	ids := make([]int64, len(memberships))
	for i, m := range memberships {
		ids[i] = m.WorkspaceID
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM workspace_members WHERE user_id = $1 AND workspace_id <> ALL($2)`,
		userID, ids); err != nil {
		return err
	}
	// Add the current set; a row that already exists only has its role
	// brought up to date, so a same-set re-sync leaves nothing changed.
	for _, m := range memberships {
		if _, err := tx.Exec(ctx,
			`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)
				ON CONFLICT (workspace_id, user_id) DO UPDATE SET role = EXCLUDED.role`,
			m.WorkspaceID, userID, m.Role); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) ListMembershipsForUser(ctx context.Context, userID int64) ([]store.Membership, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT workspace_id, role FROM workspace_members
		WHERE user_id = $1 ORDER BY workspace_id`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]store.Membership(nil), rows, pgx.RowToStructByPos[store.Membership])
}

func (s *Store) ListWorkspacesForUser(ctx context.Context, userID int64) ([]*store.Workspace, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+workspaceCols+` FROM workspaces
		WHERE id IN (SELECT workspace_id FROM workspace_members WHERE user_id = $1)
		ORDER BY forge, prefix`, userID)
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanWorkspace)
}

const userCols = `id, forge, forge_uuid, email, display_name,
	COALESCE(forge_workspaces, 'null'::jsonb), COALESCE(forge_owned_workspaces, 'null'::jsonb),
	created_at, last_login_at`

func (s *Store) UpsertUser(ctx context.Context, u *store.User) error {
	// The forge workspace snapshot is replaced wholesale: the identity
	// fetch either succeeded as a whole or failed the login, so an empty
	// list here is the forge's answer, not a partial read.
	wss, err := marshalStrings(u.ForgeWorkspaces)
	if err != nil {
		return err
	}
	owned, err := marshalStrings(u.ForgeOwnedWorkspaces)
	if err != nil {
		return err
	}
	return s.pool.QueryRow(ctx, `
		INSERT INTO users (forge, forge_uuid, email, display_name, forge_workspaces, forge_owned_workspaces)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (forge, forge_uuid) DO UPDATE
			SET email = EXCLUDED.email,
				display_name = EXCLUDED.display_name,
				forge_workspaces = EXCLUDED.forge_workspaces,
				forge_owned_workspaces = EXCLUDED.forge_owned_workspaces,
				last_login_at = now()
		RETURNING id, created_at, last_login_at`,
		u.Forge, u.ForgeUUID, u.Email, u.DisplayName, wss, owned,
	).Scan(&u.ID, &u.CreatedAt, &u.LastLoginAt)
}

func marshalStrings(ss []string) ([]byte, error) {
	if len(ss) == 0 {
		return nil, nil
	}
	return json.Marshal(ss)
}

func (s *Store) UserByID(ctx context.Context, id int64) (*store.User, error) {
	return s.scanUser(s.pool.QueryRow(ctx,
		`SELECT `+userCols+` FROM users WHERE id = $1`, id))
}

func (s *Store) ListUsers(ctx context.Context) ([]*store.User, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+userCols+` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return collect(rows, s.scanUser)
}

func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	// Sessions, MCP tokens and authorization codes go with the user via
	// ON DELETE CASCADE.
	return affected(s.pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, id))
}

func (s *Store) scanUser(row rowScanner) (*store.User, error) {
	var u store.User
	var wss, owned []byte
	err := row.Scan(&u.ID, &u.Forge, &u.ForgeUUID, &u.Email, &u.DisplayName,
		&wss, &owned, &u.CreatedAt, &u.LastLoginAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := unmarshalStrings(wss, &u.ForgeWorkspaces); err != nil {
		return nil, fmt.Errorf("user %d: bad forge_workspaces: %w", u.ID, err)
	}
	if err := unmarshalStrings(owned, &u.ForgeOwnedWorkspaces); err != nil {
		return nil, fmt.Errorf("user %d: bad forge_owned_workspaces: %w", u.ID, err)
	}
	return &u, nil
}

// unmarshalStrings is marshalStrings' inverse: a NULL column (read as
// "null") leaves dst nil.
func unmarshalStrings(raw []byte, dst *[]string) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func (s *Store) CreateSession(ctx context.Context, sess *store.Session) error {
	return s.pool.QueryRow(ctx, `
		INSERT INTO sessions (token_hash, user_id, expires_at)
		VALUES ($1, $2, $3)
		RETURNING created_at`,
		sess.TokenHash, sess.UserID, sess.ExpiresAt,
	).Scan(&sess.CreatedAt)
}

func (s *Store) UserBySession(ctx context.Context, tokenHash string) (*store.User, error) {
	// Expired sessions are simply never matched; rows are cleaned up lazily
	// when the same token is presented again.
	u, err := s.scanUser(s.pool.QueryRow(ctx, `
		SELECT `+userCols+` FROM users
		WHERE id = (SELECT user_id FROM sessions WHERE token_hash = $1 AND expires_at > now())`,
		tokenHash))
	if errors.Is(err, store.ErrNotFound) {
		_, _ = s.pool.Exec(ctx,
			`DELETE FROM sessions WHERE token_hash = $1 AND expires_at <= now()`, tokenHash)
	}
	return u, err
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	return affected(s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash))
}

func (s *Store) CreateOAuthCode(ctx context.Context, c *store.OAuthCode) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO oauth_codes (code_hash, user_id, client_id, redirect_uri, code_challenge, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		c.CodeHash, c.UserID, c.ClientID, c.RedirectURI, c.CodeChallenge, c.ExpiresAt)
	return err
}

func (s *Store) ConsumeOAuthCode(ctx context.Context, codeHash string) (*store.OAuthCode, error) {
	// The delete is the claim: of two exchanges racing on one code, one
	// gets the row and the other nothing. An expired code is deleted all
	// the same and answers as absent.
	var c store.OAuthCode
	err := s.pool.QueryRow(ctx, `
		DELETE FROM oauth_codes WHERE code_hash = $1
		RETURNING code_hash, user_id, client_id, redirect_uri, code_challenge, expires_at`,
		codeHash).Scan(&c.CodeHash, &c.UserID, &c.ClientID, &c.RedirectURI, &c.CodeChallenge, &c.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !c.ExpiresAt.After(time.Now()) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *Store) CreateMCPToken(ctx context.Context, t *store.MCPToken) error {
	return s.pool.QueryRow(ctx, `
		INSERT INTO mcp_tokens (token_hash, user_id, client_name, expires_at)
		VALUES ($1, $2, $3, $4)
		RETURNING created_at`,
		t.TokenHash, t.UserID, t.ClientName, t.ExpiresAt,
	).Scan(&t.CreatedAt)
}

func (s *Store) UserByMCPToken(ctx context.Context, tokenHash string) (*store.User, error) {
	u, err := s.scanUser(s.pool.QueryRow(ctx, `
		SELECT `+userCols+` FROM users
		WHERE id = (SELECT user_id FROM mcp_tokens WHERE token_hash = $1 AND expires_at > now())`,
		tokenHash))
	if errors.Is(err, store.ErrNotFound) {
		_, _ = s.pool.Exec(ctx,
			`DELETE FROM mcp_tokens WHERE token_hash = $1 AND expires_at <= now()`, tokenHash)
	}
	return u, err
}
