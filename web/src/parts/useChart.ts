import { inProject, request } from '../lib/api';
import { read, toRun } from '../lib/chart';
import type { Answer, Chart } from '../lib/chart';
import { useLoad } from '../lib/data';
import type { Loaded } from '../lib/data';
import type { Range } from '../lib/dates';

/** An answer with its question. While the next answer loads, both stay as they were, so words and numbers always match. */
export interface Drawn { chart: Chart; range: Range; answer: Answer }

export function useChart(project: number, chart: Chart | undefined, range: Range): Loaded<Drawn> {
  const query = chart && toRun(chart, range);
  return useLoad<Drawn>(query ? `${project} ${JSON.stringify([query, range])}` : null, async (signal) => {
    const body = await request<{ results: unknown[]; hasMore?: boolean }>('POST', inProject(project, '/query/'), { query }, signal);
    return { chart: chart!, range, answer: read(chart!, range, body) };
  });
}
