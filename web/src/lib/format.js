export function fmtDuration(sec) {
  if (sec == null || sec < 0) return '';
  if (sec < 60) return `${Math.round(sec)}s`;
  const mins = Math.round(sec / 60);
  if (mins < 60) return `${mins} min`;
  const hrs = Math.floor(mins / 60);
  const rem = mins % 60;
  if (hrs < 48) return rem ? `${hrs}h ${rem}m` : `${hrs}h`;
  return `${Math.round(hrs / 24)} days`;
}

// Strict adds are spaced ~1.1s apart and capped per run so other mashes get a turn.
const STRICT_GAP_SEC = 1.1;

// Rough cost of a full rebuild, before the server has looked at the target playlist.
export function estimateRebuild(trackCount, strict) {
  const n = Math.max(0, trackCount || 0);
  if (!strict) {
    return { requests: Math.max(1, Math.ceil(n / 100)), seconds: 0 };
  }
  return { requests: n + Math.ceil(n / 100), seconds: n * STRICT_GAP_SEC };
}

// How many 24h windows a job of `requests` calls needs under `budget`, given current usage.
export function budgetDays(requests, usage) {
  const budget = usage?.dailyBudget || 0;
  if (!budget) return 0;
  const left = Math.max(0, budget - (usage?.last24h || 0));
  if (requests <= left) return 0;
  return 1 + Math.ceil((requests - left) / budget);
}
