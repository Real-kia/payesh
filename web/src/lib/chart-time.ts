/**
 * Labels local clock times, with dates to make midnight crossings clear.
 * `dateOnly` applies only while ticks are a day or more apart; closer ticks need their time.
 */
export function chartTimeLabels(timestamps: number[], timezone: string, dateOnly = false): string[] {
  if (dateOnly && timestamps.length > 1 && timestamps[1] - timestamps[0] < 86400 - 3600) dateOnly = false;
  const date = new Intl.DateTimeFormat('en', { month: 'short', day: 'numeric', timeZone: timezone });
  const time = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone: timezone });
  let previousDay = '';
  return timestamps.map((timestamp) => {
    const milliseconds = timestamp * 1000;
    const day = date.format(milliseconds);
    if (dateOnly) return day;
    const label = time.format(milliseconds);
    const showDate = day !== previousDay;
    previousDay = day;
    return showDate ? `${label}\n${day}` : label;
  });
}
