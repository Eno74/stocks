// Types shared by the whole page. The stocks types live in stocks/model.ts.

/** The signed-in account (GET /api/auth/me). */
export interface Account {
  id: number;
  email: string;
}

/** One row of the Bank of Korea ECOS "100 key statistics" list (GET /api/economy/indicators). */
export interface EconomyIndicator {
  category: string;
  name: string;
  /** Null when ECOS has no number for the latest period. */
  value: number | null;
  unit: string;
  /** The ECOS period as given: YYYY, YYYYQn, YYYYMM or YYYYMMDD. */
  period: string;
}

/** One daily won-dollar closing rate (GET /api/economy/usdkrw). */
export interface RatePoint {
  /** YYYY-MM-DD */
  date: string;
  value: number;
}
