const EXCLUDED_PATTERNS = [
  /node_modules/,
  /routeTree\.gen\.ts$/,
  /\.test\.[jt]sx?$/,
  /^src\/shared\/test\//,
  /^src\/test\//,
];

export function normalizeSourcePath(filePath) {
  const normalized = filePath
    .replace(/\\/g, '/')
    .replace(/\?.*$/, '')
    .replace(/tsr-(?:split|shared)=[^/]+$/, '');
  const marker = '/src/';
  const idx = normalized.lastIndexOf(marker);
  if (idx !== -1) {
    return `src/${normalized.slice(idx + marker.length)}`;
  }
  return normalized.replace(/^(?:\.\.\/)+/, '').replace(/^apps\/web\//, '').replace(/^\/+/, '');
}

export function isIncludedSource(filePath) {
  const rawNormalized = filePath.replace(/\\/g, '/');
  if (rawNormalized.includes('/node_modules/') || rawNormalized.startsWith('node_modules/')) {
    return false;
  }
  const normalized = normalizeSourcePath(filePath);
  if (!normalized.startsWith('src/') || !/\.[jt]sx?$/.test(normalized)) {
    return false;
  }
  return !EXCLUDED_PATTERNS.some((pattern) => pattern.test(normalized));
}
