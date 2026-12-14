/**
 * The codes quarry answers (Go `quarry.Codes`), each named as Go's
 * `client.Code` constants name them, without the prefix. A refusal's
 * `ApiError.code` is matched against them:
 * `err instanceof ApiError && err.code === Code.PreconditionFailed`. The
 * package's tests hold the set equal to the server's catalog
 * (testdata/error_codes.json). An application may answer codes of its own
 * beside these, so `ApiError.code` stays a `string`.
 */
export const Code = {
  /** 422: query too expensive. */
  QueryTooExpensive: "E2061",
  /** 422: invalid array value. */
  InvalidArray: "E2062",
  /** 422: input too large. */
  InputTooLarge: "E2063",
  /** 422: operation not allowed. */
  OpNotAllowed: "E2064",
  /** 422: sort value too large to page. */
  CursorTooLarge: "E2065",
  /** 422: too many operations. */
  TooManyOps: "E2066",
  /** 422: invalid list parameter. */
  InvalidListParam: "E2067",
  /** 422: test op cannot compile to SQL. */
  TestOpSQL: "E2068",
  /** 422: patch operation cannot compile to SQL. */
  OpNotSQLCompilable: "E2070",
  /** 422: unknown field. */
  UnknownField: "E2071",
  /** 422: invalid operator. */
  InvalidOperator: "E2072",
  /** 422: value type mismatch. */
  ValueTypeMismatch: "E2073",
  /** 422: depth exceeded. */
  DepthExceeded: "E2074",
  /** 422: invalid patch operation. */
  InvalidPatchOp: "E2075",
  /** 422: patch field not found. */
  PatchFieldNotFound: "E2076",
  /** 422: patch value invalid. */
  PatchValueInvalid: "E2077",
  /** 404: schema not found. */
  SchemaNotFound: "E2078",
  /** 422: sort field not allowed. */
  SortFieldNotAllowed: "E2079",
  /** 422: sort field limit exceeded. */
  SortFieldLimit: "E2081",
  /** 422: invalid cursor. */
  InvalidCursor: "E2082",
  /** 422: invalid relation. */
  InvalidRelation: "E2083",
  /** 422: patch policy forbidden. */
  PatchPolicyForbidden: "E2084",
  /** 422: patch policy value violation. */
  PatchPolicyValue: "E2085",
  /** 422: invalid JSON. */
  InvalidJSON: "E2086",
  /** 422: invalid enum value. */
  InvalidEnumValue: "E2087",
  /** 422: array too large. */
  ArrayTooLarge: "E2088",
  /** 422: max conditions exceeded. */
  MaxConditions: "E2089",
  /** 422: required member missing. */
  RequiredMember: "E2090",
  /** 422: member not writable. */
  MemberNotWritable: "E2091",
  /** 409: member differs from the stored value. */
  StoredValueDiffers: "E2092",
  /** 409: a unique value or the key is held already. */
  Conflict: "E2093",
  /** 412: precondition failed. */
  PreconditionFailed: "E2094",
  /** 428: precondition required. */
  PreconditionRequired: "E2095",
  /** 422: too many rows in a create batch. */
  TooManyCreateRows: "E2096",
  /** 422: rows of a batch share a key or unique value. */
  DuplicateBatchRows: "E2097",
  /** 422: the request reaches too many rows. */
  TooManyRows: "E2098",
  /** 409: a reference refuses the write. */
  ReferenceViolated: "E2099",
  /** 422: a check constraint refuses the row. */
  CheckViolated: "E2100",
  /** 404: no row with this key. */
  NotFound: "E2101",
  /** 400: preference not applied. */
  PreferenceRefused: "E2102",
  /** 422: conflict target not scoped to the tenant. */
  ConflictTargetUnscoped: "E2103",
  /** 422: conflict target holds a server-filled column. */
  ConflictTargetFilled: "E2104",
  /** 400: invalid geo coordinates. */
  InvalidGeoCoords: "E2112",
  /** 400: invalid distance value. */
  InvalidDistance: "E2113",
  /** 400: invalid geo polygon. */
  InvalidGeoPolygon: "E2114",
  /** 400: geo operator not supported by dialect. */
  GeoNotSupported: "E2115",
  /** 400: invalid UUID. */
  InvalidUUID: "E2116",
  /** 422: patch verb not allowed on relation field. */
  RelationVerbNotAllowed: "E2117",
  /** 422: relation patch value must be array. */
  RelationValueInvalid: "E2118",
  /** 422: relation patch values exceed maximum. */
  RelationPatchTooLarge: "E2119",
  /** 500: schema encoding failed. */
  SchemaEncodingFailed: "E2120",
  /** 500: schema view failed. */
  SchemaViewFailed: "E2121",
  /** 500: tenant scope unbound. */
  TenantUnbound: "E2122",
  /** 415: unsupported media type. */
  UnsupportedMediaType: "E2123",
} as const;

/** A code quarry answers: one of {@link Code}'s values. */
export type Code = (typeof Code)[keyof typeof Code];
