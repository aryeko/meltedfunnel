import { useRef } from 'react';
import { inProject, request } from '../lib/api';
import { read, toRun } from '../lib/chart';
import type { Answer, Chart } from '../lib/chart';
import { useLoad } from '../lib/data';
import type { Loaded } from '../lib/data';
import type { Range } from '../lib/dates';

/** An answer with its question. While the next answer loads, both stay as they were, so words and numbers always match. */
export interface Drawn { chart: Chart; range: Range; answer: Answer; /** When the server worked it out, if that was for an earlier question. */ asOf?: string }

export function useChart(project: number, chart: Chart | undefined, range: Range): Loaded<Drawn> {
  const fresh = useRef(false); // true when the person asked for new numbers
  const query = chart && toRun(chart, range);
  const loaded = useLoad<Drawn>(query ? `${project} ${JSON.stringify([query, range])}` : null, async (signal) => {
    const refresh = fresh.current ? 'force_blocking' : 'blocking';
    fresh.current = false;
    const body = await request<{ results: unknown[]; hasMore?: boolean; last_refresh?: string }>('POST', inProject(project, '/query/'), { query, refresh }, signal);
    return { chart: chart!, range, answer: read(chart!, range, body), asOf: body.last_refresh };
  });
  return { ...loaded, reload: () => { fresh.current = true; loaded.reload(); } };
}
