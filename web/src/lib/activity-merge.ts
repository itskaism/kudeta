// SPDX-License-Identifier: AGPL-3.0-or-later
import type { Activity } from "./types";

// Live tails and history pages overlap and can arrive out of order. `seq` is the
// stable identity, so replaying a frame must replace rather than duplicate.
export function mergeActivities(current: Activity[], incoming: Activity[]): Activity[] {
  const bySeq = new Map<number, Activity>();
  for (const activity of current) bySeq.set(activity.seq, activity);
  for (const activity of incoming) bySeq.set(activity.seq, activity);
  return [...bySeq.values()].sort((left, right) => left.seq - right.seq);
}
