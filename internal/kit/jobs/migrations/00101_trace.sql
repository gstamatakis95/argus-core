-- additive: older versions do not read this column
-- The span a job was asked for in, as a traceparent of W3C Trace Context, so that the trace of a job leads to the
-- request behind it. Empty when nothing was traced.
ALTER TABLE jobs ADD COLUMN trace text;
