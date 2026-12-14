import { createHash } from 'node:crypto';
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

export function storeCoverageAsset(dir: string, source?: string, sourceMap?: unknown) {
  const data = JSON.stringify({ source, sourceMap });
  const id = createHash('sha256').update(data).digest('hex');
  const assets = join(dir, 'assets');
  mkdirSync(assets, { recursive: true });
  try {
    writeFileSync(join(assets, id), data, { flag: 'wx' });
  } catch (error) {
    // Parallel workers share immutable assets. Reporting starts after all workers exit.
    if ((error as NodeJS.ErrnoException).code !== 'EEXIST') throw error;
  }
  return id;
}
