-- 001_initial.sql: initial schema for the e-Library API.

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
