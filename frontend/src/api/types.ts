// TypeScript types mirroring the backend wire DTOs in
// backend/app/api/dto.go and backend/app/api/analytics_dto.go.
//
// Conventions (see the Go DTO comments):
//   - money / price / quantity values are JSON numbers (6 dp on the wire);
//   - returns / ratios / percentages are JSON numbers (12 dp on the wire);
//   - timestamps are RFC3339 UTC strings; date-only values are YYYY-MM-DD;
//   - nullable fields are `T | null`; collections are always `[]`, never null;
//   - request decimal inputs accept a JSON number or numeric string.
// Requests use snake_case field names matching the backend JSON tags.

// --- primitives / enums ---

export type DecimalInput = number | string;

export type JsonValue =
  | string
  | number
  | boolean
  | null
  | JsonValue[]
  | { [key: string]: JsonValue };

export type Mode = "live" | "backtest";
export type Side = "LONG" | "SHORT";
export type EntryStatus = "OPEN" | "PARTIALLY_CLOSED" | "CLOSED";
export type Source = "live" | "backtest" | "manual";
export type ExitReason = "SL" | "TP" | "MANUAL" | "UNKNOWN";
export type ReasonSource = "INFERRED" | "EXPLICIT" | "BROKER" | "MANUAL";
export type CashFlowType = "DEPOSIT" | "WITHDRAWAL" | "DIVIDEND" | "ADJUSTMENT";
export type Actor = "api" | "ui" | "framework";
export type AuditAction = "CREATE" | "UPDATE" | "DELETE";
export type AuditEntityType = "tracker" | "entry" | "exit" | "cash_flow";
export type SLTPField = "SL" | "TP";
export type SLTPHistorySource = "framework" | "user";

export type WarningCode =
  | "SL_ABOVE_ENTRY"
  | "TP_BELOW_ENTRY"
  | "SL_BELOW_ENTRY"
  | "TP_ABOVE_ENTRY"
  | "MISSING_SL"
  | "MISSING_TP"
  | "MISSING_MARK";

export type RangeReturnBasis = "full_history" | "excludes_first_day_return";
export type TradeKind = "open" | "closed";
export type OverviewTrackerStatus = "active" | "stale";

// --- trackers ---

/** Shared tracker representation embedded in detail and list summaries. */
export interface Tracker {
  id: string;
  key: string;
  mode: Mode;
  name: string;
  strategy_name: string | null;
  run_id: string | null;
  broker_account: string | null;
  base_currency: string;
  started_at: string;
  ended_at: string | null;
  meta: JsonValue;
  notes: string | null;
  tags: string[];
  archived: boolean;
  recompute_pending: boolean;
  last_valued_date: string | null;
  expected_last_session: string | null;
  stale: boolean;
  created_at: string;
  updated_at: string;
  last_seen_at: string;
}

/** GET /trackers/{id} and PUT/PATCH /trackers mutations. */
export interface TrackerDetail extends Tracker {
  cash: number | null;
  equity: number | null;
  twr: number | null;
  open_lots: number;
  realized_pnl: number;
  win_rate: number | null;
}

/** One row of GET /trackers. */
export interface TrackerSummary extends Tracker {
  equity: number | null;
  twr: number | null;
  open_lots: number;
  realized_pnl: number;
  win_rate: number | null;
}

export interface TrackersListResponse {
  trackers: TrackerSummary[];
}

export interface TrackerUpsertRequest {
  mode: Mode;
  name: string;
  strategy_name?: string | null;
  run_id?: string | null;
  broker_account?: string | null;
  base_currency?: string;
  started_at: string;
  ended_at?: string | null;
  meta?: JsonValue;
}

export interface TrackerPatchRequest {
  notes?: string | null;
  tags?: string[] | null;
  archived?: boolean;
}

export interface TrackerListParams {
  mode?: Mode;
  archived?: boolean;
}

// --- entries ---

export interface Entry {
  id: string;
  tracker_id: string;
  external_id: string | null;
  order_ref: string | null;
  symbol: string;
  side: Side;
  quantity: number;
  remaining_quantity: number;
  entry_price: number;
  entry_time: string;
  commission: number;
  initial_sl: number | null;
  initial_tp: number | null;
  current_sl: number | null;
  current_tp: number | null;
  status: EntryStatus;
  source: Source;
  notes: string | null;
  tags: string[];
  planned_rr: number | null;
  created_at: string;
  updated_at: string;
}

/** Entry create/patch response: entry fields plus non-fatal warnings. */
export interface EntryMutationResponse extends Entry {
  warnings: WarningCode[];
}

export interface EntriesListResponse {
  entries: Entry[];
}

export interface EntryDetail {
  entry: Entry;
  exits: Exit[];
  history: SLTPHistory[];
  realized_pnl: number;
  realized_r: number | null;
}

export interface EntryCreateRequest {
  symbol: string;
  side: Side;
  quantity: DecimalInput;
  price: DecimalInput;
  executed_at: string;
  commission?: DecimalInput;
  stop_loss?: DecimalInput | null;
  take_profit?: DecimalInput | null;
  order_ref?: string | null;
  external_id?: string | null;
  source?: Source;
  notes?: string | null;
  tags?: string[] | null;
}

export interface EntryPatchRequest {
  price?: DecimalInput;
  quantity?: DecimalInput;
  commission?: DecimalInput;
  executed_at?: string;
  symbol?: string;
  side?: Side;
  notes?: string | null;
  tags?: string[] | null;
  stop_loss?: DecimalInput | null;
  take_profit?: DecimalInput | null;
  initial_sl?: DecimalInput | null;
  initial_tp?: DecimalInput | null;
}

export interface EntryListParams {
  status?: EntryStatus | EntryStatus[];
  symbol?: string;
  /** RFC3339 timestamp. */
  from?: string;
  /** RFC3339 timestamp. */
  to?: string;
}

// --- exits ---

export interface Exit {
  id: string;
  tracker_id: string;
  entry_id: string;
  external_id: string | null;
  quantity: number;
  price: number;
  exit_time: string;
  commission: number;
  reason: ExitReason;
  reason_source: ReasonSource;
  source: Source;
  realized_pnl: number;
  realized_r: number | null;
  notes: string | null;
  created_at: string;
  updated_at: string;
}

export interface ExitsCreateResponse {
  allocations: Exit[];
  created: boolean;
}

export interface ExitCreateRequest {
  quantity: DecimalInput;
  price: DecimalInput;
  executed_at: string;
  commission?: DecimalInput;
  external_id?: string | null;
  entry_id?: string | null;
  order_ref?: string | null;
  symbol?: string | null;
  reason?: ExitReason | null;
  notes?: string | null;
  source?: Source;
}

export interface ExitPatchRequest {
  price?: DecimalInput;
  quantity?: DecimalInput;
  commission?: DecimalInput;
  executed_at?: string;
  reason?: ExitReason;
  notes?: string | null;
}

// --- SL/TP history ---

export interface SLTPHistory {
  id: string;
  entry_id: string;
  field: SLTPField;
  old_price: number | null;
  new_price: number | null;
  changed_at: string;
  source: SLTPHistorySource;
}

// --- cash flows ---

export interface CashFlow {
  id: string;
  tracker_id: string;
  type: CashFlowType;
  amount: number;
  occurred_at: string;
  symbol: string | null;
  external_id: string | null;
  external: boolean;
  note: string | null;
  created_at: string;
  updated_at: string;
}

export interface CashFlowsListResponse {
  cash_flows: CashFlow[];
}

export interface CashFlowCreateRequest {
  type: CashFlowType;
  amount: DecimalInput;
  occurred_at: string;
  note?: string | null;
  symbol?: string | null;
  external_id?: string | null;
}

export interface CashFlowPatchRequest {
  type?: CashFlowType;
  amount?: DecimalInput;
  occurred_at?: string;
  symbol?: string | null;
  note?: string | null;
}

export interface CashFlowListParams {
  /** RFC3339 timestamp. */
  from?: string;
  /** RFC3339 timestamp. */
  to?: string;
}

// --- audit ---

export interface AuditEntry {
  id: string;
  tracker_id: string;
  entity_type: AuditEntityType;
  entity_id: string;
  action: AuditAction;
  before: JsonValue;
  after: JsonValue;
  at: string;
  actor: Actor;
}

export interface AuditListResponse {
  audit: AuditEntry[];
}

export interface AuditListParams {
  entity_type?: AuditEntityType | string;
  entity_id?: string;
  tracker_id?: string;
}

// --- analytics: performance metrics ---

export interface MonthlyReturn {
  /** YYYY-MM in America/New_York calendar dates. */
  month: string;
  return: number;
}

export interface PerformanceMetrics {
  starting_value: number | null;
  ending_value: number | null;
  net_deposits: number;
  trading_days: number;
  total_return: number | null;
  range_return_basis: RangeReturnBasis;
  cagr: number | null;
  volatility: number | null;
  sharpe: number | null;
  sortino: number | null;
  max_drawdown: number;
  max_drawdown_peak_date: string | null;
  max_drawdown_trough_date: string | null;
  monthly_returns: MonthlyReturn[];
  exposure: number;
  avg_fraction_invested: number | null;
}

// --- analytics: trade statistics ---

export interface RDistribution {
  below_neg_2: number;
  neg_2_to_neg_1: number;
  neg_1_to_0: number;
  zero_to_1: number;
  one_to_2: number;
  two_to_3: number;
  three_and_up: number;
}

export interface SideStats {
  count: number;
  win_rate: number | null;
  net_pnl: number;
}

export interface ExitReasonStat {
  count: number;
  net_pnl: number;
}

export interface ExitReasonsStats {
  SL: ExitReasonStat;
  TP: ExitReasonStat;
  MANUAL: ExitReasonStat;
  UNKNOWN: ExitReasonStat;
}

export interface TradeStats {
  total_trades: number;
  wins: number;
  losses: number;
  scratches: number;
  win_rate: number | null;
  gross_profit: number;
  gross_loss: number;
  net_realized_pnl: number;
  profit_factor: number | null;
  average_win: number | null;
  average_loss: number | null;
  payoff_ratio: number | null;
  expectancy: number | null;
  expectancy_r: number | null;
  average_realized_r: number | null;
  average_planned_rr: number | null;
  r_distribution: RDistribution;
  max_consecutive_wins: number;
  max_consecutive_losses: number;
  average_holding_duration_seconds: number | null;
  long: SideStats;
  short: SideStats;
  exit_reasons: ExitReasonsStats;
}

// --- analytics: open positions ---

export interface OpenPosition {
  entry_id: string;
  tracker_id: string;
  symbol: string;
  side: Side;
  status: EntryStatus;
  quantity: number;
  remaining_quantity: number;
  entry_price: number;
  entry_time: string;
  commission: number;
  initial_sl: number | null;
  initial_tp: number | null;
  current_sl: number | null;
  current_tp: number | null;
  source: Source;
  notes: string | null;
  tags: string[];
  mark: number | null;
  mark_date: string | null;
  mark_as_of: string | null;
  unrealized_pnl: number | null;
  unrealized_r: number | null;
  planned_rr: number | null;
  current_rr: number | null;
  distance_to_sl: number | null;
  distance_to_sl_pct: number | null;
  distance_to_tp: number | null;
  distance_to_tp_pct: number | null;
  warnings: WarningCode[];
}

export interface PositionsListResponse {
  positions: OpenPosition[];
}

// --- analytics: trades ---

export interface Trade {
  entry_id: string;
  tracker_id: string;
  external_id: string | null;
  order_ref: string | null;
  symbol: string;
  side: Side;
  status: EntryStatus;
  kind: TradeKind;
  quantity: number;
  remaining_quantity: number;
  entry_price: number;
  entry_time: string;
  entry_commission: number;
  exit_commission: number;
  total_commission: number;
  initial_sl: number | null;
  initial_tp: number | null;
  current_sl: number | null;
  current_tp: number | null;
  source: Source;
  notes: string | null;
  tags: string[];
  exits: Exit[];
  history: SLTPHistory[];
  realized_pnl: number;
  realized_r: number | null;
  planned_rr: number | null;
  close_time: string | null;
  close_date: string | null;
  holding_duration_seconds: number | null;
}

export interface TradesListResponse {
  trades: Trade[];
}

export interface TradeListParams {
  symbol?: string;
  side?: Side;
  status?: EntryStatus | EntryStatus[];
  reason?: ExitReason;
  /** YYYY-MM-DD date or RFC3339 timestamp. */
  from?: string;
  /** YYYY-MM-DD date or RFC3339 timestamp. */
  to?: string;
}

// --- analytics: equity series ---

export interface EquityRow {
  trade_date: string;
  cash: number;
  positions_value: number;
  equity: number;
  external_flow: number;
  daily_return: number;
  cumulative_twr: number;
  drawdown: number;
  flags: string[];
}

export interface EquitySeries {
  range_return_basis: RangeReturnBasis;
  rows: EquityRow[];
}

export interface DateRangeParams {
  /** YYYY-MM-DD date or RFC3339 timestamp. */
  from?: string;
  /** YYYY-MM-DD date or RFC3339 timestamp. */
  to?: string;
}

// --- analytics: stats / overview ---

export interface StatsResponse {
  performance: PerformanceMetrics;
  trade_stats: TradeStats;
}

/** Overview per-tracker row: full-history summary plus status and cash. */
export interface OverviewTracker extends TrackerSummary {
  status: OverviewTrackerStatus;
  cash: number | null;
}

export interface OverviewResponse {
  mode: Mode;
  performance: PerformanceMetrics;
  trade_stats: TradeStats;
  open_lots: number;
  open_positions: OpenPosition[];
  equity_series: EquityRow[];
  trackers: OverviewTracker[];
}

export interface OverviewParams extends DateRangeParams {
  mode?: Mode;
}
