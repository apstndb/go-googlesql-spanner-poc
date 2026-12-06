-- Each After line is observed QUERY_STATS_TOP_MINUTE.TEXT.
-- Capture marker comments were removed from both versions.

-- array-typed-text | Before
@{AUTO_PARAMETER='ON'} SELECT ARRAY<`google.protobuf.Timestamp`>['seconds: 31', 'seconds: 37'] AS probe_value;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT @_auto_p0_array_ AS probe_value;

-- array-typed-wire | Before
@{AUTO_PARAMETER='ON'} SELECT ARRAY<`google.protobuf.Timestamp`>[b'\x08\x1f', b'\x08\x25'] AS probe_value;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT @_auto_p0_array_ AS probe_value;

-- array-element-casts | Before
@{AUTO_PARAMETER='ON'} SELECT [CAST('seconds: 31' AS `google.protobuf.Timestamp`), CAST('seconds: 37' AS `google.protobuf.Timestamp`)] AS probe_value;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT [CAST(@_auto_p0_string_ AS `google.protobuf.Timestamp`), CAST(@_auto_p1_string_ AS `google.protobuf.Timestamp`)] AS probe_value;

-- array-already-typed | Before
@{AUTO_PARAMETER='ON'} SELECT CAST(ARRAY<`google.protobuf.Timestamp`>['seconds: 31', 'seconds: 37'] AS ARRAY<`google.protobuf.Timestamp`>) AS probe_value;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT @_auto_p0_array_ AS probe_value;

-- array-array-empty | Before
@{AUTO_PARAMETER='ON'} SELECT CAST([] AS ARRAY<`google.protobuf.Timestamp`>) AS probe_value;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT @_auto_p0_array_ AS probe_value;

-- array-array-null | Before
@{AUTO_PARAMETER='ON'} SELECT CAST(NULL AS ARRAY<`google.protobuf.Timestamp`>) AS probe_value;
-- After
-- @{AUTO_PARAMETER='ON'} SELECT CAST(NULL AS ARRAY<`google.protobuf.Timestamp`>) AS probe_value;

-- Rejected controls (InvalidArgument, no successful After).
-- @{AUTO_PARAMETER='ON'} SELECT CAST(['seconds: 31', 'seconds: 37'] AS ARRAY<`google.protobuf.Timestamp`>) AS probe_value;
-- @{AUTO_PARAMETER='ON'} SELECT CAST([b'\x08\x1f', b'\x08\x25'] AS ARRAY<`google.protobuf.Timestamp`>) AS probe_value;
-- @{AUTO_PARAMETER='ON'} SELECT SAFE_CAST(['seconds: 31', 'seconds: 37'] AS ARRAY<`google.protobuf.Timestamp`>) AS probe_value;
-- @{AUTO_PARAMETER='ON'} SELECT CAST('seconds: 31' AS ARRAY<`google.protobuf.Timestamp`>) AS probe_value;
