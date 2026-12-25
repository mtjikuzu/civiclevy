-- +goose Up
-- Notice numbers come from one sequence so every Filing notice family shares
-- unique, monotonically increasing numbers. A refused submission never reaches
-- publication and consumes no number.
CREATE SEQUENCE filing.filing_notice_number_seq
    AS bigint
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;
ALTER SEQUENCE filing.filing_notice_number_seq OWNER TO civiclevy_owner;

REVOKE ALL ON SEQUENCE filing.filing_notice_number_seq
    FROM PUBLIC, civiclevy_runtime, civiclevy_filing_runtime;
GRANT USAGE, SELECT ON SEQUENCE filing.filing_notice_number_seq
    TO civiclevy_filing_runtime;

-- +goose Down
DROP SEQUENCE filing.filing_notice_number_seq;
