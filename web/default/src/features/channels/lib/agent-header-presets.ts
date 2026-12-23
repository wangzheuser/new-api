/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
// Only used when selecting a preset. Saved channels retain their own headers.
const codexVersion = '0.180.0'

export const AGENT_HEADER_DEFAULTS = {
  codex: {
    'User-Agent': `codex_cli_rs/${codexVersion} (Windows 10.0; x86_64) WindowsTerminal`,
    originator: 'codex_cli_rs',
    version: codexVersion,
  },
  claude: {
    'User-Agent': 'claude-cli/2.1.332 (external, cli)',
    'x-app': 'cli',
    'anthropic-version': '2023-06-01',
    'anthropic-beta': 'claude-code-20250219',
  },
} as const

export function parseAgentHeaderDefaults(
  value: string | undefined
): Record<string, string> | null {
  try {
    const parsed: unknown = JSON.parse(value || '{}')
    if (
      parsed &&
      typeof parsed === 'object' &&
      !Array.isArray(parsed) &&
      Object.values(parsed).every(
        (item) => typeof item === 'string' && item.trim() !== ''
      )
    ) {
      return parsed as Record<string, string>
    }
  } catch {
    // The form reports malformed drafts before saving.
  }
  return null
}

export function getAgentHeaderVersion(
  client: keyof typeof AGENT_HEADER_DEFAULTS,
  value: string | undefined
) {
  const headers = parseAgentHeaderDefaults(value)
  if (!headers) return null

  const normalized = new Map<string, string>()
  for (const [name, item] of Object.entries(headers)) {
    const key = name.trim().toLowerCase()
    if (normalized.has(key) || /[\r\n]/.test(item)) return null
    normalized.set(key, item.trim())
  }

  const version = normalized
    .get('user-agent')
    ?.match(/^[^/\s]+\/(\d\w*(?:[.+-]\w+)*)(?:\s|$)/)?.[1]
  if (!version) return null

  // Claude's anthropic-version is an API date, not the client's version.
  const declared = client === 'codex' ? normalized.get('version') : undefined
  return {
    version,
    matches: declared === undefined ? undefined : declared === version,
  }
}
