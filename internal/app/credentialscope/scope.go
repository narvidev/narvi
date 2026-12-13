// Package credentialscope reads what one session's provider-credential
// resolution is keyed on (technical plan §29.4), for the two places that
// resolve it: the sandbox's credential delivery
// (httpapi.ProviderCredentialsDelivery) and the counter-reviewer's choice
// of an opposing model (sessionactor's reviewCredentialedProviders), plus
// the dispatch gate, which refuses a turn whose model only a withheld
// personal link could run, or whose model's resolved credential is of a
// kind its runtime does not accept. Each of them loads a Scope here and
// lists its candidates through it, so the three cannot key resolution
// differently; delivery and the gate pick each provider's credential
// through Winners, so they cannot pick differently either.
//
// Whether the user scope is read at all is providercredential.
// UserScopeTarget's decision, the one rule; this package only supplies it
// with facts read fresh: the session row the caller has just loaded, and
// the session's github_pr_sessions membership, read from that table on
// every Load, never cached.
package credentialscope

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/reposource"
)

// PRSessionReader is the github_pr_sessions reverse lookup Load reads
// membership through (postgres.GitHubPRSessionStore satisfies it).
// pgx.ErrNoRows means the session is not a pull request's review session.
type PRSessionReader interface {
	GetBySessionID(ctx context.Context, sessionID pgtype.UUID) (sqlcgen.GithubPrSession, error)
}

// CandidateLister is the provider_credentials read a Scope lists through
// (postgres.ProviderCredentialStore satisfies it).
type CandidateLister interface {
	ListForResolution(ctx context.Context, repoFullNames []string, environmentID, userID *string) ([]sqlcgen.ProviderCredential, error)
}

// Scope is one session's resolution inputs: the repos and environment its
// deployment-scope candidates key on, and the facts the user-scope rule
// reads.
type Scope struct {
	// RepoFullNames is every "owner/repo" of sessions.repos whose clone
	// URL parses, primary first (§3.4, "position 0 = primary"). A repo
	// that does not parse is skipped, never an error: one malformed entry
	// must not withhold every other repo's credential.
	//
	// It is empty for a pull request's review session whose head is not
	// known to be a branch of its base repository
	// (reposource.ReviewHeadInBaseRepository; technical plan §30.4): a
	// pull request from a fork, a deleted fork's, one opened while its head
	// could not be read (no branch yet), a legacy session still naming the
	// fork, and one whose claim no mention has recorded yet (its
	// head_in_base NULL, unknown until a mention reads the head). The
	// sandbox agent fetches these credentials once, at boot, so a session
	// a mention later repairs gets them at its next boot. Its spec names the base repository, but its sandbox runs the
	// pull request's head -- code a person outside the base repository may
	// have written -- and its agent runtime runs tools over it, so the
	// base repository's repository-scoped credentials are not resolved for
	// it; the environment and global scopes are, as for any review session.
	RepoFullNames []string
	// EnvironmentID is sessions.environment_id, stringified; nil when the
	// session has no Environment.
	EnvironmentID *string
	// Origin is what providercredential.UserScopeTarget decides from.
	Origin providercredential.SessionOrigin
}

// Load builds sessionRow's Scope, reading its github_pr_sessions
// membership through prSessions. A failed membership read is an error,
// never "not a review session": taken as the latter, it would resolve a
// review session's requester's personal link. So is a sessions.repos value
// that is not a JSON list.
func Load(ctx context.Context, prSessions PRSessionReader, sessionRow sqlcgen.Session) (Scope, error) {
	repoFullNames, err := repoFullNames(sessionRow.Repos)
	if err != nil {
		return Scope{}, fmt.Errorf("credentialscope: parse session repos: %w", err)
	}

	review := true
	claim, err := prSessions.GetBySessionID(ctx, sessionRow.ID)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return Scope{}, fmt.Errorf("credentialscope: read github pr session: %w", err)
		}
		review = false
	}
	if review && !reposource.ReviewHeadInBaseRepository(claim.RepoFullName, claim.HeadInBase, sessionRow.Repos) {
		repoFullNames = nil
	}

	scope := Scope{
		RepoFullNames: repoFullNames,
		Origin: providercredential.SessionOrigin{
			Child:             sessionRow.ParentSessionID.Valid,
			PullRequestReview: review,
		},
	}
	if sessionRow.EnvironmentID.Valid {
		id := sessionRow.EnvironmentID.String()
		scope.EnvironmentID = &id
	}
	if sessionRow.CreatedBy.Valid {
		scope.Origin.CreatedBy = sessionRow.CreatedBy.String()
	}
	return scope, nil
}

// ForUnattendedSession is the Scope of a session not created yet that
// will name repoURLs as its repositories, primary first, with no
// Environment, no creator, no parent and no pull request: what an
// automation's run creates (app/automation's fan-out), read by its launch
// check before the session exists (technical plan §45.3), as Load would
// read the row the fan-out inserts. A URL that does not parse is skipped,
// as Load skips it. It reads no user-scope row: no one created the
// session.
func ForUnattendedSession(repoURLs ...string) Scope {
	return Scope{RepoFullNames: fullNamesOf(repoURLs)}
}

// UserID is the users.id whose user-scope rows this session's resolution
// reads, or nil when it reads none -- providercredential.UserScopeTarget,
// the one rule.
func (s Scope) UserID() *string {
	id, ok := providercredential.UserScopeTarget(s.Origin)
	if !ok {
		return nil
	}
	return &id
}

// Candidates lists every provider_credentials row this session's
// resolution considers: its repos', its environment's and the global rows,
// and its user-scope rows only when UserID names someone.
func (s Scope) Candidates(ctx context.Context, lister CandidateLister) ([]sqlcgen.ProviderCredential, error) {
	return lister.ListForResolution(ctx, s.RepoFullNames, s.EnvironmentID, s.UserID())
}

// Winners picks, for each provider, the one credential this session's
// resolution delivers out of rows, its candidates (Candidates):
// providercredential.Resolve's most specific scope, and within the
// repository scope the first repository of RepoFullNames, primary first
// (§3.4) -- an order ListForResolution's query does not guarantee, so it
// is established here, before Resolve, whose same-scope tie goes to the
// first candidate. The sandbox's credential delivery and the dispatch
// gate's credential-kind check both pick through it, so the kind the gate
// reads is the kind the sandbox is given.
func (s Scope) Winners(rows []sqlcgen.ProviderCredential) map[providercredential.Provider]sqlcgen.ProviderCredential {
	repoRank := make(map[string]int, len(s.RepoFullNames))
	for i, name := range s.RepoFullNames {
		repoRank[name] = i
	}
	byProvider := make(map[providercredential.Provider][]providercredential.Candidate[sqlcgen.ProviderCredential], len(rows))
	for _, row := range rows {
		p := providercredential.Provider(row.Provider)
		byProvider[p] = append(byProvider[p], providercredential.Candidate[sqlcgen.ProviderCredential]{
			Scope: providercredential.Scope(row.Scope),
			Value: row,
		})
	}
	winners := make(map[providercredential.Provider]sqlcgen.ProviderCredential, len(byProvider))
	for p, candidates := range byProvider {
		// Only the repository scope can tie: a global row has no target
		// and an environment row is this session's one environment's, so
		// both rank -1 and keep their order (a stable sort).
		sort.SliceStable(candidates, func(i, j int) bool {
			return repoTieBreakRank(candidates[i], repoRank) < repoTieBreakRank(candidates[j], repoRank)
		})
		if winner, ok := providercredential.Resolve(candidates); ok {
			winners[p] = winner
		}
	}
	return winners
}

// repoTieBreakRank is candidate's position in repoRank when it is a
// repository row of a repository this session names, and -1 otherwise
// (any other scope, or -- defensively -- a repository row of a repository
// the session does not name), so it sorts before every ranked repository
// row and never takes part in the tie-break this exists for.
func repoTieBreakRank(candidate providercredential.Candidate[sqlcgen.ProviderCredential], repoRank map[string]int) int {
	if candidate.Scope != providercredential.ScopeRepo || candidate.Value.ScopeTargetID == nil {
		return -1
	}
	rank, ok := repoRank[*candidate.Value.ScopeTargetID]
	if !ok {
		return -1
	}
	return rank
}

// Providers returns, for each provider this session's resolution reaches,
// the kind of the credential it resolves to (resolved: what its sandbox is
// delivered, Winners' pick), and the providers its creator's own link
// carries that this resolution withholds (personal). The dispatch gate
// reads both from one call: personal and resolved's providers are
// providercredential.PersonalLinkOnly's inputs, and resolved's kinds
// agentruntime.CheckModel's. personal is empty whenever the session
// resolves its creator's link (nothing is withheld) or has no creator
// (there is no one whose link it would be).
func (s Scope) Providers(ctx context.Context, lister CandidateLister) (resolved map[providercredential.Provider]providercredential.Kind, personal map[providercredential.Provider]bool, err error) {
	// Listed for the creator whether or not the rule resolves their link:
	// which side their user-scope rows fall on is decided below, by the
	// same rule Candidates applies.
	var creator *string
	if s.Origin.CreatedBy != "" {
		id := s.Origin.CreatedBy
		creator = &id
	}
	rows, err := lister.ListForResolution(ctx, s.RepoFullNames, s.EnvironmentID, creator)
	if err != nil {
		return nil, nil, fmt.Errorf("credentialscope: list provider credentials: %w", err)
	}

	withheld := s.UserID() == nil
	candidates := make([]sqlcgen.ProviderCredential, 0, len(rows))
	personal = make(map[providercredential.Provider]bool)
	for _, row := range rows {
		if providercredential.Scope(row.Scope) == providercredential.ScopeUser && withheld {
			personal[providercredential.Provider(row.Provider)] = true
			continue
		}
		candidates = append(candidates, row)
	}
	winners := s.Winners(candidates)
	resolved = make(map[providercredential.Provider]providercredential.Kind, len(winners))
	for p, winner := range winners {
		resolved[p] = providercredential.Kind(winner.Kind)
	}
	return resolved, personal, nil
}

// repoFullNames reads sessions.repos' raw JSONB into the "owner/repo" full
// names its clone URLs parse to, in order, skipping any that do not.
func repoFullNames(rawRepos []byte) ([]string, error) {
	if len(rawRepos) == 0 {
		return nil, nil
	}
	var repos []struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(rawRepos, &repos); err != nil {
		return nil, err
	}
	urls := make([]string, len(repos))
	for i, repo := range repos {
		urls[i] = repo.URL
	}
	return fullNamesOf(urls), nil
}

// fullNamesOf is the "owner/repo" full names urls parse to, in order,
// skipping any that do not.
func fullNamesOf(urls []string) []string {
	fullNames := make([]string, 0, len(urls))
	for _, raw := range urls {
		owner, name, err := reposource.ParseOwnerRepo(raw)
		if err != nil {
			continue
		}
		fullNames = append(fullNames, owner+"/"+name)
	}
	return fullNames
}
