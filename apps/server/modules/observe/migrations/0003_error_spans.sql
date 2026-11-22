-- Error spans by time: the trace list's status filter starts from them (few rows, cheap to maintain).
CREATE INDEX spans_error_idx ON observe.spans (project_id, start_time, trace_id) WHERE status_code = 2;
