// SPDX-License-Identifier: AGPL-3.0-or-later

export function KudetaMark({ className }: { className?: string }) {
  return (
    <svg aria-hidden="true" viewBox="0 0 256 256" fill="currentColor" className={className}>
      <path d="M28 16H80V60L28 112Z M28 148L160 16H232L120 128L232 240H156L80 164V240H28Z" />
    </svg>
  );
}
