package postgres

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/amlun/linda/backend"
	"github.com/jackc/pgx/v5/pgconn"
)

// Restrict second-based intervals before converting or sending them to SQL. This
// is also small enough to preserve integral seconds in PostgreSQL's interval math.
const maxDelaySeconds = math.MaxInt64 / int64(time.Second)

func validateDelay(delay int64) error {
	if delay < 0 || delay > maxDelaySeconds {
		return errors.New("postgres delay must be nonnegative and fit time.Duration")
	}
	return nil
}

func validateText(value, field string) error {
	if value == "" || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return fmt.Errorf("postgres %s must be nonempty valid UTF-8 without NUL", field)
	}
	return nil
}

func validateRouting(queue, id string) error {
	if err := validateText(queue, "queue"); err != nil {
		return err
	}
	return validateText(id, "job ID")
}

func encodeJob(job *backend.Job) ([]byte, error) {
	if err := validateJob(job); err != nil {
		return nil, err
	}
	data, err := json.Marshal(job)
	if err != nil {
		return nil, fmt.Errorf("encode postgres job %q: %w", job.ID, err)
	}
	return data, nil
}

func validateJob(job *backend.Job) error {
	if job == nil {
		return errors.New("postgres job must not be nil")
	}
	if err := validateRouting(job.Queue, job.ID); err != nil {
		return err
	}
	if job.Period < 0 || job.Period > maxDelaySeconds {
		return errors.New("postgres job period must be nonnegative and fit time.Duration")
	}
	if job.Retry < 0 {
		return errors.New("postgres job retry must be nonnegative")
	}
	return nil
}

func validateReservation(r backend.Reservation) error {
	if err := validateRouting(r.Queue, r.ID); err != nil {
		return err
	}
	if err := validateText(r.Token, "lease token"); err != nil {
		return err
	}
	return nil
}

func validateCompletion(c backend.Completion) error {
	if err := validateDelay(c.Delay); err != nil {
		return err
	}
	if !c.Reschedule && c.Delay != 0 {
		return errors.New("postgres acknowledgment must have zero delay")
	}
	return nil
}

func newToken() (string, error) {
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", fmt.Errorf("postgres lease token: %w", err)
	}
	return hex.EncodeToString(token[:]), nil
}

func duplicateError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return fmt.Errorf("%w: %w", backend.ErrJobExists, err)
	}
	return err
}
