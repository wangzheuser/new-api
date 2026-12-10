/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.
*/
import { resolveChannelTestStream } from './channel-test-endpoints'

export const DEFAULT_CHANNEL_TEST_PROMPT = 'hi'
export const MAX_CHANNEL_TEST_PROMPT_BYTES = 16 * 1024

/** Reads one channel's saved test prompt without making browser storage mandatory. */
export function readChannelTestPrompt(channelId: number): string {
  try {
    return (
      window.localStorage.getItem(`channel-test-prompt:${channelId}`) ??
      DEFAULT_CHANNEL_TEST_PROMPT
    )
  } catch {
    return DEFAULT_CHANNEL_TEST_PROMPT
  }
}

/** Persists one channel's test prompt while allowing the current test to continue. */
export function writeChannelTestPrompt(
  channelId: number,
  prompt: string
): void {
  try {
    window.localStorage.setItem(`channel-test-prompt:${channelId}`, prompt)
  } catch {
    // The current test can continue even when browser storage is unavailable.
  }
}

export function readChannelTestStream(channelId: number): boolean {
  try {
    return (
      window.localStorage.getItem(`channel-test-stream:${channelId}`) === 'true'
    )
  } catch {
    return false
  }
}

export function writeChannelTestStream(
  channelId: number,
  stream: boolean
): void {
  try {
    window.localStorage.setItem(
      `channel-test-stream:${channelId}`,
      String(stream)
    )
  } catch {
    // The current test can continue even when browser storage is unavailable.
  }
}

export function readChannelTestStreamForEndpoint(
  channelId: number,
  endpointType: string
): boolean {
  return resolveChannelTestStream(
    readChannelTestStream(channelId),
    endpointType
  )
}

/** Measures UTF-8 bytes to match the backend prompt limit. */
export function getChannelTestPromptByteLength(prompt: string): number {
  return new TextEncoder().encode(prompt).length
}
