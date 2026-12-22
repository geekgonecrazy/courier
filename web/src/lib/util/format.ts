import type { CalendarEvent, MailAddress } from '$lib/api/types';

/** Compact list date: time for today, "Mon 16 Dec" within the year, else "16 Dec 2025". */
export function formatListDate(iso: string | null | undefined): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return '';
  const now = new Date();
  const sameDay = (a: Date, b: Date) =>
    a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
  if (sameDay(d, now)) return d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' });
  if (d.getFullYear() === now.getFullYear()) {
    return d.toLocaleDateString(undefined, { weekday: 'short', day: 'numeric', month: 'short' });
  }
  return d.toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' });
}

/** Full date and time for the reading view. */
export function formatFullDate(iso: string | null | undefined): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return '';
  return d.toLocaleString(undefined, {
    weekday: 'short',
    day: 'numeric',
    month: 'short',
    year: 'numeric',
    hour: '2-digit',
    minute: '2-digit'
  });
}

/** "Ada Lovelace" or the bare address when there is no display name. */
export function formatAddress(a: MailAddress | null | undefined): string {
  if (!a) return '';
  return a.name || a.email || '(no address)';
}

/** The compact participant plus the underlying email: "Ada Lovelace <ada@example.com>". */
export function formatAddressDetail(a: MailAddress | null | undefined): string {
  if (!a) return '';
  if (!a.name) return a.email || '(no address)';
  return a.email ? `${a.name} <${a.email}>` : a.name;
}

/** A participant that can reveal the underlying email on click. */
export function formatParticipant(a: MailAddress | null | undefined, expanded = false): string {
  return expanded ? formatAddressDetail(a) : formatAddress(a);
}

export function formatAddressList(list: MailAddress[] | undefined): string {
  return (list ?? []).map(formatAddress).join(', ');
}

/** Human-readable size: "1.2 KB", "3.4 MB". */
export function formatSize(bytes: number): string {
  if (!bytes) return '';
  const units = ['B', 'KB', 'MB', 'GB'];
  let n = bytes;
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return `${n >= 10 || i === 0 ? Math.round(n) : n.toFixed(1)} ${units[i]}`;
}

/**
 * Formats an event's start: a date for all-day events, otherwise a time.
 * Floating times (no time zone) and all-day dates are shown exactly as
 * written in the calendar, i.e. in UTC; zoned times in the viewer's zone.
 */
export function formatEventTime(ev: CalendarEvent, end: boolean): string {
  const iso = end ? ev.endAt : ev.startAt;
  if (!iso) return '';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return '';
  if (ev.allDay) {
    return d.toLocaleDateString(undefined, { weekday: 'short', day: 'numeric', month: 'short' });
  }
  const zoned = end ? ev.endTimeZone : ev.startTimeZone;
  return d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', timeZone: zoned || 'UTC' });
}

/** Date range label like "18 Dec – 31 Dec 2026". */
export function formatRange(from: Date, to: Date): string {
  const opts: Intl.DateTimeFormatOptions = { day: 'numeric', month: 'short' };
  const sameYear = from.getFullYear() === to.getFullYear();
  const left = from.toLocaleDateString(undefined, sameYear ? opts : { ...opts, year: 'numeric' });
  const right = to.toLocaleDateString(undefined, { ...opts, year: 'numeric' });
  return `${left} – ${right}`;
}

/** Local midnight: the default calendar window starts at the viewer's day, not UTC's. */
export function localMidnight(d: Date): Date {
  return new Date(d.getFullYear(), d.getMonth(), d.getDate());
}

export function addDays(d: Date, n: number): Date {
  const out = new Date(d);
  out.setUTCDate(out.getUTCDate() + n);
  return out;
}

function localDayKey(d: Date): string {
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
}

/**
 * Groups events into calendar days. Timed events go by their day in the
 * viewer's time zone; all-day events (stored as UTC dates) by that date.
 * Either way the key is a plain YYYY-MM-DD.
 */
export function groupByDay(events: CalendarEvent[]): Map<string, CalendarEvent[]> {
  const out = new Map<string, CalendarEvent[]>();
  for (const ev of events) {
    const key = ev.allDay ? ev.startAt.slice(0, 10) : localDayKey(new Date(ev.startAt));
    const list = out.get(key) ?? [];
    list.push(ev);
    out.set(key, list);
  }
  return out;
}

export function isToday(dayKey: string): boolean {
  return dayKey === localDayKey(new Date());
}

/** Formats a YYYY-MM-DD day key as a heading, independent of the time zone. */
export function formatDayHeading(dayKey: string): string {
  const d = new Date(`${dayKey}T00:00:00Z`);
  return d.toLocaleDateString(undefined, { weekday: 'long', day: 'numeric', month: 'long', timeZone: 'UTC' });
}
