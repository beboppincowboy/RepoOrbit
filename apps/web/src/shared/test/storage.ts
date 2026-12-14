export function mockWindowStorage(options: { refuseWrites?: boolean; dropWrites?: boolean } = {}) {
  // Stored entries are own properties, as in the browser, so Object.keys lists them.
  const storage = Object.create({
    getItem(this: Record<string, string>, key: string): string | null {
      return Object.hasOwn(this, key) ? this[key] : null;
    },
    setItem(this: Record<string, string>, key: string, value: string): void {
      if (options.refuseWrites) throw new Error('QuotaExceededError');
      if (!options.dropWrites) this[key] = String(value);
    },
    removeItem(this: Record<string, string>, key: string): void {
      delete this[key];
    },
  }) as Storage;

  if (typeof globalThis.window !== 'undefined') {
    const originalDesc = Object.getOwnPropertyDescriptor(globalThis.window, 'localStorage');
    Object.defineProperty(globalThis.window, 'localStorage', {
      value: storage,
      configurable: true,
      writable: true,
    });
    return {
      storage,
      restore() {
        if (originalDesc) {
          Object.defineProperty(globalThis.window, 'localStorage', originalDesc);
        } else {
          Reflect.deleteProperty(globalThis.window, 'localStorage');
        }
      },
    };
  }

  const originalWindow = globalThis.window;
  globalThis.window = { localStorage: storage } as unknown as Window & typeof globalThis;
  return {
    storage,
    restore() {
      if (originalWindow === undefined) Reflect.deleteProperty(globalThis, 'window');
      else globalThis.window = originalWindow;
    },
  };
}
