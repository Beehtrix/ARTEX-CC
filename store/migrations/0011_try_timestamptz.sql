-- Payload timestamps (closed_at, released_at) come from imports and older
-- servers too, so a malformed one reads as missing instead of failing the
-- whole query. STABLE because the text cast depends on the session time zone.
CREATE OR REPLACE FUNCTION try_timestamptz(value text) RETURNS timestamptz AS $$
BEGIN
    RETURN value::timestamptz;
EXCEPTION WHEN others THEN
    RETURN NULL;
END;
$$ LANGUAGE plpgsql STABLE STRICT;
