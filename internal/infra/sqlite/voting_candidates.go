// The candidate registry: the standing contenders a session's roster selects
// from, and the denormalised tally the ballot path keeps in step with the votes.
package sqlite

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/pplmx/aurora/internal/domain/voting"
)

func (r *VotingRepository) SaveCandidate(candidate *voting.Candidate) error {
	_, err := r.q().Exec(
		`INSERT OR REPLACE INTO candidates (id, name, party, program, description, image_url, vote_count, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		candidate.ID, candidate.Name, candidate.Party, candidate.Program, "", candidate.ImageURL, candidate.VoteCount, candidate.CreatedAt,
	)
	return err
}

func (r *VotingRepository) GetCandidate(id string) (*voting.Candidate, error) {
	row := r.q().QueryRow(
		`SELECT id, name, party, program, description, image_url, vote_count, created_at FROM candidates WHERE id = ?`,
		id,
	)
	c := &voting.Candidate{}
	var desc string
	err := row.Scan(&c.ID, &c.Name, &c.Party, &c.Program, &desc, &c.ImageURL, &c.VoteCount, &c.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	return c, err
}

// IncrementCandidateVoteCount atomically increments a candidate's stored
// vote_count, closing the TOCTOU window in CastVoteUseCase where the count
// was read into a struct, incremented in memory, then written back — under
// concurrent votes to the same candidate one increment was silently lost
// (both readers saw N, both wrote N+1).
//
// The conditional UPDATE relies on SQLite's per-connection write
// serialization: exactly one writer at a time, so no increments are lost.
// Returns ErrNotFound if the candidate does not exist (e.g. deleted
// concurrently between the use case's existence check and this call).
func (r *VotingRepository) IncrementCandidateVoteCount(candidateID string) error {
	res, err := r.q().Exec(
		`UPDATE candidates SET vote_count = vote_count + 1 WHERE id = ?`,
		candidateID,
	)
	if err != nil {
		return fmt.Errorf("increment candidate vote count: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("increment candidate vote count rows: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *VotingRepository) ListCandidates(limit, offset int) ([]*voting.Candidate, error) {
	return r.listCandidates("", nil, limit, offset)
}

// votingCandidateMatchFilter is the definition of a candidate match: the stored
// column folded by SQL LOWER contains the folded and escaped term.
// ListMatchingCandidates uses it as the scan fallback and as the re-check
// applied to index candidates.
const votingCandidateMatchFilter = `lower(id) LIKE ? ESCAPE '\' OR lower(name) LIKE ? ESCAPE '\'
		OR lower(party) LIKE ? ESCAPE '\' OR lower(program) LIKE ? ESCAPE '\'`

// votingCandidateSearch covers the columns candidate search reads. The column
// order matches the placeholders in votingCandidateMatchFilter.
var votingCandidateSearch = searchTable{
	index:   ftsTable{base: "candidates", columns: []string{"id", "name", "party", "program"}},
	filter:  votingCandidateMatchFilter,
	rowid:   "rowid",
	columns: 4,
}

// ListMatchingCandidates searches the ballot by id, name, party and program, so a
// search finds a candidate whose row is not on the loaded page.
func (r *VotingRepository) ListMatchingCandidates(term string, limit, offset int) ([]*voting.Candidate, error) {
	like, ok := likeContains(term)
	if !ok {
		return r.ListCandidates(limit, offset)
	}
	where, args, matched, err := votingCandidateSearch.where(r.db, r.ftsAvailable, term, like)
	if err != nil {
		return nil, err
	}
	if !matched {
		return nil, nil
	}
	return r.listCandidates(where, args, limit, offset)
}

// listCandidates is the one paged read: ListCandidates and ListMatchingCandidates
// differ only in the WHERE clause, and both keep the newest-first order.
func (r *VotingRepository) listCandidates(where string, args []any, limit, offset int) ([]*voting.Candidate, error) {
	if limit <= 0 {
		limit = -1
	}
	if offset < 0 {
		offset = 0
	}
	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.q().Query(
		`SELECT id, name, party, program, description, image_url, vote_count, created_at
		 FROM candidates `+where+` ORDER BY created_at DESC, id LIMIT ? OFFSET ?`,
		queryArgs...,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var candidates []*voting.Candidate
	for rows.Next() {
		c := &voting.Candidate{}
		var desc string
		if err := rows.Scan(&c.ID, &c.Name, &c.Party, &c.Program, &desc, &c.ImageURL, &c.VoteCount, &c.CreatedAt); err != nil {
			return nil, err
		}
		candidates = append(candidates, c)
	}
	return candidates, rows.Err()
}

// GetCandidatesByIDs returns the stored candidates for the requested ids in one
// query. The results page reads a fixed roster; fetching each candidate with a
// separate point query made the page pay one round trip per candidate even
// though the tally itself is now one grouped scan. Ids that no longer exist are
// simply absent from the map, which the use case treats as a deleted candidate
// (zero votes, id only), preserving the previous per-id behaviour.
func (r *VotingRepository) GetCandidatesByIDs(ids []string) (map[string]*voting.Candidate, error) {
	if len(ids) == 0 {
		return map[string]*voting.Candidate{}, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := r.q().Query(
		`SELECT id, name, party, program, description, image_url, vote_count, created_at
		 FROM candidates WHERE id IN (`+placeholders+`)`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("read candidates: %w", err)
	}
	defer func() { _ = rows.Close() }()

	found := make(map[string]*voting.Candidate, len(ids))
	for rows.Next() {
		c := &voting.Candidate{}
		var description string
		if err := rows.Scan(&c.ID, &c.Name, &c.Party, &c.Program, &description, &c.ImageURL, &c.VoteCount, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan candidate: %w", err)
		}
		found[c.ID] = c
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate candidates: %w", err)
	}
	return found, nil
}
