-- Each After line is observed QUERY_STATS_TOP_MINUTE.TEXT.
-- Capture marker comments were removed from both versions.

-- new-parenthesized | Before
@{AUTO_PARAMETER='ON'} SELECT NEW `google.protobuf.Timestamp`(31 AS seconds) AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT NEW `google.protobuf.Timestamp`(@_auto_p0_int64_ AS seconds) AS p;

-- new-braced | Before
@{AUTO_PARAMETER='ON'} SELECT NEW `google.protobuf.Timestamp` { seconds: 31 } AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT NEW `google.protobuf.Timestamp` { seconds: @_auto_p0_int64_ } AS p;

-- select-as-scalar | Before
@{AUTO_PARAMETER='ON'} SELECT (SELECT AS `google.protobuf.Timestamp` 31 AS seconds) AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT (SELECT AS `google.protobuf.Timestamp` @_auto_p0_int64_ AS seconds) AS p;

-- select-as-from | Before
@{AUTO_PARAMETER='ON'} SELECT p FROM (SELECT AS `google.protobuf.Timestamp` 31 AS seconds) AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT p FROM (SELECT AS `google.protobuf.Timestamp` @_auto_p0_int64_ AS seconds) AS p;

-- explicit-text | Before
@{AUTO_PARAMETER='ON'} SELECT CAST('seconds: 31' AS `google.protobuf.Timestamp`) AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT CAST(@_auto_p0_string_ AS `google.protobuf.Timestamp`) AS p;

-- explicit-bytes | Before
@{AUTO_PARAMETER='ON'} SELECT CAST(b'\x08\x1f' AS `google.protobuf.Timestamp`) AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT CAST(@_auto_p0_bytes_ AS `google.protobuf.Timestamp`) AS p;

-- implicit-text | Before
@{AUTO_PARAMETER='ON'} SELECT COALESCE(CAST(NULL AS `google.protobuf.Timestamp`), 'seconds: 31') AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT COALESCE(CAST(NULL AS `google.protobuf.Timestamp`), @_auto_p0_proto_) AS p;

-- implicit-bytes | Before
@{AUTO_PARAMETER='ON'} SELECT COALESCE(CAST(NULL AS `google.protobuf.Timestamp`), b'\x08\x1f') AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT COALESCE(CAST(NULL AS `google.protobuf.Timestamp`), @_auto_p0_proto_) AS p;

-- safe-invalid | Before
@{AUTO_PARAMETER='ON'} SELECT SAFE_CAST('unknown_field: 31' AS `google.protobuf.Timestamp`) AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT SAFE_CAST(@_auto_p0_string_ AS `google.protobuf.Timestamp`) AS p;

-- inferred-map-array | Before
@{AUTO_PARAMETER='ON'} SELECT ARRAY<`google.protobuf.Timestamp`>[{ seconds: 31 }][OFFSET(0)] AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT ARRAY<`google.protobuf.Timestamp`>[{ seconds: @_auto_p0_int64_ }][OFFSET(@_auto_p1_int64_)] AS p;

-- inferred-map-struct | Before
@{AUTO_PARAMETER='ON'} SELECT STRUCT<p `google.protobuf.Timestamp`>({ seconds: 31 }).p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT STRUCT<p `google.protobuf.Timestamp`>({ seconds: @_auto_p0_int64_ }).p;

-- implicit-bytes-array | Before
@{AUTO_PARAMETER='ON'} SELECT ARRAY<`google.protobuf.Timestamp`>[b'\x08\x1f'][OFFSET(0)] AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT @_auto_p0_array_[OFFSET(@_auto_p1_int64_)] AS p;

-- text-nanos | Before
@{AUTO_PARAMETER='ON'} SELECT CAST('seconds: 31 nanos: 1' AS `google.protobuf.Timestamp`) AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT CAST(@_auto_p0_string_ AS `google.protobuf.Timestamp`) AS p;

-- proto-collision-_auto_p0_proto_ | Before
@{AUTO_PARAMETER='ON'} SELECT @_auto_p0_proto_ AS supplied, COALESCE(CAST(NULL AS `google.protobuf.Timestamp`), 'seconds: 31') AS p;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT @_auto_p0_proto_ AS supplied, COALESCE(CAST(NULL AS `google.protobuf.Timestamp`), @_auto_p0_proto_0_) AS p;
