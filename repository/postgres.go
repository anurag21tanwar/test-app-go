// Package repository provides the PostgreSQL-backed data store for the e-Library API.
package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"e-library/models"
)

// PostgresStore is the PostgreSQL-backed implementation of Store.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore opens a connection pool to the given DSN and verifies connectivity.
func NewPostgresStore(ctx context.Context, dsn string) (*PostgresStore, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("open pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return &PostgresStore{pool: pool}, nil
}

// Close releases the connection pool.
func (s *PostgresStore) Close() {
	s.pool.Close()
}

// Migrate creates the schema tables if they do not already exist.
func (s *PostgresStore) Migrate(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS books (
			title             TEXT PRIMARY KEY,
			available_copies  INT  NOT NULL CHECK (available_copies >= 0)
		);
		CREATE TABLE IF NOT EXISTS loans (
			name_of_borrower  TEXT        NOT NULL,
			book_title        TEXT        NOT NULL REFERENCES books(title),
			loan_date         TIMESTAMPTZ NOT NULL,
			return_date       TIMESTAMPTZ NOT NULL,
			extended          BOOLEAN     NOT NULL DEFAULT FALSE,
			PRIMARY KEY (name_of_borrower, book_title)
		);
	`)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

// pgErrCode returns the PostgreSQL error code for err, or "" if err is not a *pgconn.PgError.
func pgErrCode(err error) string {
	var pge *pgconn.PgError
	if errors.As(err, &pge) {
		return pge.Code
	}
	return ""
}

// AddBook inserts a book. Returns ErrDuplicateBook on a title conflict.
func (s *PostgresStore) AddBook(book models.BookDetail) error {
	_, err := s.pool.Exec(context.Background(),
		`INSERT INTO books (title, available_copies) VALUES ($1, $2)`,
		book.Title, book.AvailableCopies,
	)
	if pgErrCode(err) == "23505" { // unique_violation
		return ErrDuplicateBook
	}
	return err
}

// GetBook returns the book with the given title.
func (s *PostgresStore) GetBook(title string) (models.BookDetail, error) {
	var b models.BookDetail
	err := s.pool.QueryRow(context.Background(),
		`SELECT title, available_copies FROM books WHERE title = $1`,
		title,
	).Scan(&b.Title, &b.AvailableCopies)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.BookDetail{}, ErrBookNotFound
	}
	return b, err
}

// DeleteBook removes a book. Returns ErrBookNotFound if no such book exists and
// ErrBookHasActiveLoans if a foreign-key constraint prevents deletion.
func (s *PostgresStore) DeleteBook(title string) error {
	tag, err := s.pool.Exec(context.Background(),
		`DELETE FROM books WHERE title = $1`,
		title,
	)
	if pgErrCode(err) == "23503" { // foreign_key_violation
		return ErrBookHasActiveLoans
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrBookNotFound
	}
	return nil
}

// CreateLoan verifies the book exists, has stock, and the borrower has no duplicate
// active loan, then decrements stock and inserts the loan — all within a transaction.
func (s *PostgresStore) CreateLoan(loan models.LoanDetail) error {
	ctx := context.Background()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var copies int
	err = tx.QueryRow(ctx,
		`SELECT available_copies FROM books WHERE title = $1 FOR UPDATE`,
		loan.BookTitle,
	).Scan(&copies)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrBookNotFound
	}
	if err != nil {
		return err
	}
	if copies <= 0 {
		return ErrNoStock
	}

	if _, err = tx.Exec(ctx,
		`UPDATE books SET available_copies = available_copies - 1 WHERE title = $1`,
		loan.BookTitle,
	); err != nil {
		return err
	}

	_, err = tx.Exec(ctx,
		`INSERT INTO loans (name_of_borrower, book_title, loan_date, return_date, extended)
		 VALUES ($1, $2, $3, $4, $5)`,
		loan.NameOfBorrower, loan.BookTitle, loan.LoanDate, loan.ReturnDate, loan.Extended,
	)
	if pgErrCode(err) == "23505" { // unique_violation on (name_of_borrower, book_title) PK
		return ErrDuplicateLoan
	}
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// UpdateLoanExpiry extends an active loan by the given number of days and returns
// the updated record.
func (s *PostgresStore) UpdateLoanExpiry(name, title string, days int) (models.LoanDetail, error) {
	ctx := context.Background()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return models.LoanDetail{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var extended bool
	err = tx.QueryRow(ctx,
		`SELECT extended FROM loans
		 WHERE name_of_borrower = $1 AND book_title = $2
		 FOR UPDATE`,
		name, title,
	).Scan(&extended)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.LoanDetail{}, ErrLoanNotFound
	}
	if err != nil {
		return models.LoanDetail{}, err
	}
	if extended {
		return models.LoanDetail{}, ErrLoanAlreadyExtended
	}

	var loan models.LoanDetail
	err = tx.QueryRow(ctx,
		`UPDATE loans
		 SET return_date = return_date + ($1 || ' days')::interval, extended = TRUE
		 WHERE name_of_borrower = $2 AND book_title = $3
		 RETURNING name_of_borrower, book_title, loan_date, return_date, extended`,
		days, name, title,
	).Scan(&loan.NameOfBorrower, &loan.BookTitle, &loan.LoanDate, &loan.ReturnDate, &loan.Extended)
	if err != nil {
		return models.LoanDetail{}, err
	}

	return loan, tx.Commit(ctx)
}

// DeleteLoan removes the active loan for (name, title).
func (s *PostgresStore) DeleteLoan(name, title string) error {
	tag, err := s.pool.Exec(context.Background(),
		`DELETE FROM loans WHERE name_of_borrower = $1 AND book_title = $2`,
		name, title,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrLoanNotFound
	}
	return nil
}

// IncrementStock adds one available copy back to the book's stock.
func (s *PostgresStore) IncrementStock(title string) error {
	tag, err := s.pool.Exec(context.Background(),
		`UPDATE books SET available_copies = available_copies + 1 WHERE title = $1`,
		title,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrBookNotFound
	}
	return nil
}
