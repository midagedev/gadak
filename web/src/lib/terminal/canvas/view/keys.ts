// What a key sends. A key that only types a character is left to the browser, which then puts the character into the text
// field: that way dead keys, AltGr, input methods and the menu of accents all end up in the same place, and nothing has
// two ways to the program.
//
// Sources: "XTerm Control Sequences" and "modifyOtherKeys" by Thomas Dickey, and
// <https://sw.kovidgoyal.net/kitty/keyboard-protocol/>. That Option with an arrow moves by words (ESC b, ESC f) on a Mac,
// and that Alt with an arrow is sent as Ctrl elsewhere, are habits of xterm.js that shells are set up for.

import type { Modes } from './engine'

/** The parts of a KeyboardEvent that matter. */
export interface Key {
  type: string
  key: string
  code: string
  keyCode: number
  shiftKey: boolean
  altKey: boolean
  ctrlKey: boolean
  metaKey: boolean
  repeat: boolean
  getModifierState?(name: string): boolean
}

export interface KeySettings {
  mac: boolean
  /** Option is Alt and doesn't type special characters. Only for a Mac. */
  optionIsMeta: boolean
}

/** The bytes to send, or 'text' if the browser should type it, or 'none' if nothing is to be sent. */
export type Encoded = { send: string } | 'text' | 'none'

const ESC = '\x1b'

/** Keys that end in a letter: CSI 1 ; modifiers letter. */
const LETTERS: Record<string, string> = {
  ArrowUp: 'A', ArrowDown: 'B', ArrowRight: 'C', ArrowLeft: 'D', Home: 'H', End: 'F',
  F1: 'P', F2: 'Q', F3: 'R', F4: 'S',
} // prettier-ignore
/** Keys that end in a tilde: CSI number ; modifiers ~. */
const NUMBERS: Record<string, number> = {
  Insert: 2, Delete: 3, PageUp: 5, PageDown: 6,
  F5: 15, F6: 17, F7: 18, F8: 19, F9: 20, F10: 21, F11: 23, F12: 24,
  F13: 25, F14: 26, F15: 28, F16: 29, F17: 31, F18: 32, F19: 33, F20: 34,
} // prettier-ignore
/** Keys that have a character of their own. */
const CONTROLS: Record<string, number> = { Escape: 27, Enter: 13, Tab: 9, Backspace: 127 }

/** Numbers that only kitty's protocol has. */
const KITTY: Record<string, number> = {
  CapsLock: 57358, ScrollLock: 57359, NumLock: 57360, PrintScreen: 57361, Pause: 57362, ContextMenu: 57363,
  F13: 57376, F14: 57377, F15: 57378, F16: 57379, F17: 57380, F18: 57381, F19: 57382, F20: 57383,
  F21: 57384, F22: 57385, F23: 57386, F24: 57387,
} // prettier-ignore
const KITTY_MODIFIERS: Record<string, number> = {
  ShiftLeft: 57441, ControlLeft: 57442, AltLeft: 57443, MetaLeft: 57444,
  ShiftRight: 57447, ControlRight: 57448, AltRight: 57449, MetaRight: 57450,
} // prettier-ignore
/** Keys of the number block by what they do. */
const KITTY_PAD: Record<string, number> = {
  '0': 57399, '1': 57400, '2': 57401, '3': 57402, '4': 57403, '5': 57404, '6': 57405, '7': 57406, '8': 57407,
  '9': 57408, '.': 57409, ',': 57409, '/': 57410, '*': 57411, '-': 57412, '+': 57413, Enter: 57414, '=': 57415,
  ArrowLeft: 57417, ArrowRight: 57418, ArrowUp: 57419, ArrowDown: 57420, PageUp: 57421, PageDown: 57422,
  Home: 57423, End: 57424, Insert: 57425, Delete: 57426, Clear: 57427,
} // prettier-ignore

/** What a key of a US keyboard types, with and without Shift. */
const US: Record<string, [string, string]> = {
  Backquote: ['`', '~'], Minus: ['-', '_'], Equal: ['=', '+'], BracketLeft: ['[', '{'], BracketRight: [']', '}'],
  Backslash: ['\\', '|'], Semicolon: [';', ':'], Quote: ["'", '"'], Comma: [',', '<'], Period: ['.', '>'],
  Slash: ['/', '?'], Space: [' ', ' '],
} // prettier-ignore
for (const [at, shifted] of Array.from(')!@#$%^&*(').entries()) US[`Digit${at}`] = [String(at), shifted]
for (const letter of 'abcdefghijklmnopqrstuvwxyz') {
  US[`Key${letter.toUpperCase()}`] = [letter, letter.toUpperCase()]
}

function modifiers(key: Key): number {
  return (key.shiftKey ? 1 : 0) | (key.altKey ? 2 : 0) | (key.ctrlKey ? 4 : 0) | (key.metaKey ? 8 : 0)
}

const isCharacter = (text: string) => Array.from(text).length === 1
const isLatin = (text: string) => text.length === 1 && text < '\u0250'

/** The character of a key for a shortcut. In a layout of another script, Hangul for one, it is that of a US keyboard. */
function character(key: Key): string {
  if (isLatin(key.key)) return key.key
  return US[key.code]?.[key.shiftKey ? 1 : 0] ?? (isCharacter(key.key) ? key.key : '')
}

/** The same without Shift. */
function plainCharacter(key: Key): string {
  const typed = character(key)
  const lower = typed.toLowerCase()
  if (!key.shiftKey || lower !== typed) return lower
  // The other character of the key, if the keyboard is like a US one there.
  const us = US[key.code]
  return us && us[1] === typed ? us[0] : typed
}

/** The control character of Ctrl with a character, or null. */
function control(char: string): string | null {
  const code = char.toUpperCase().charCodeAt(0)
  if (code >= 64 && code <= 95) return String.fromCharCode(code - 64)
  // As a VT220 has them, whose keyboard couldn't type all of these otherwise.
  const at = ' 2345678/?-'.indexOf(char)
  return at < 0 ? null : '\x00\x00\x1b\x1c\x1d\x1e\x1f\x7f\x1f\x7f\x1f'[at]!
}

/** Whether AltGr, or Ctrl with Alt in its place, types this character. */
function isAltGraph(key: Key, mac: boolean): boolean {
  if (mac) return false
  if (key.getModifierState?.('AltGraph')) return true
  // Windows reports AltGr as both. What it types isn't what the key alone would.
  return key.ctrlKey && key.altKey && isCharacter(key.key) && !/^[a-z0-9 ]$/i.test(key.key)
}

export function encodeKey(key: Key, modes: Modes, settings: KeySettings): Encoded {
  // An input method has the key, or a dead key waits for the next one.
  if (key.keyCode === 229 || key.key === 'Process' || key.key === 'Dead' || key.key === 'Unidentified') return 'text'
  const typesText = isCharacter(key.key)
  const altGraph = typesText && isAltGraph(key, settings.mac)
  const mods = altGraph ? modifiers(key) & 1 : modifiers(key)
  // Option types characters of its own.
  const option = settings.mac && !settings.optionIsMeta && typesText && key.altKey && !key.ctrlKey
  if (option || altGraph) if (!(modes.kitty & 8)) return key.type === 'keydown' ? 'text' : 'none'
  if (modes.kitty) return encodeKitty(key, mods, modes)
  if (key.type !== 'keydown') return 'none'
  // Shortcuts of the browser and the system.
  if (mods & 8) return 'none'
  return encodeLegacy(key, mods, modes, settings, typesText)
}

function encodeLegacy(key: Key, mods: number, modes: Modes, settings: KeySettings, typesText: boolean): Encoded {
  const level = modes.modifyOtherKeys
  const other = (code: number): Encoded => ({ send: `${ESC}[27;${mods + 1};${code}~` })
  const alt = mods & 2 ? ESC : ''

  const letter = LETTERS[key.key]
  if (letter) {
    if (mods === 2 && (key.key === 'ArrowLeft' || key.key === 'ArrowRight')) {
      if (settings.mac) return { send: ESC + (key.key === 'ArrowLeft' ? 'b' : 'f') }
      return { send: `${ESC}[1;5${letter}` }
    }
    if (mods) return { send: `${ESC}[1;${mods + 1}${letter}` }
    const single = key.key.startsWith('F') || modes.applicationCursor
    return { send: `${ESC}${single ? 'O' : '['}${letter}` }
  }
  const number = NUMBERS[key.key]
  if (number) return { send: `${ESC}[${number}${mods ? `;${mods + 1}` : ''}~` }

  const code = CONTROLS[key.key]
  if (code) {
    if (key.key === 'Tab' && mods === 1) return { send: `${ESC}[Z` }
    if (mods && (level === 2 || (level === 1 && key.key === 'Enter'))) return other(code)
    if (key.key === 'Backspace') return { send: alt + (mods & 4 ? '\b' : '\x7f') }
    if (key.key === 'Enter') return { send: alt + (modes.linefeedNewline ? '\r\n' : '\r') }
    return { send: alt + String.fromCharCode(code) }
  }

  if (!typesText) return 'none'
  if (!(mods & 6)) return 'text'
  const char = settings.mac && mods & 2 ? (US[key.code]?.[mods & 1] ?? character(key)) : character(key)
  if (!char) return 'none'
  const byte = mods & 4 ? control(char) : null
  if (level === 2 || (level === 1 && mods & 4 && byte === null)) return other(char.codePointAt(0)!)
  if (mods & 4) return byte === null ? { send: alt + char } : { send: alt + byte }
  return { send: ESC + char }
}

function encodeKitty(key: Key, mods: number, modes: Modes): Encoded {
  const flags = modes.kitty
  const [events, alternates, all, texts] = [flags & 2, flags & 4, flags & 8, flags & 16]
  const event = key.type === 'keyup' ? 3 : key.repeat ? 2 : 1
  if (event === 3 && !events) return 'none'
  // Shortcuts of the browser and the system stay theirs unless the program wants every key.
  if (mods & 8 && !all) return 'none'

  let bits = mods
  if (all) {
    if (key.getModifierState?.('CapsLock')) bits |= 64
    if (key.getModifierState?.('NumLock')) bits |= 128
  }
  const suffix = () => {
    const kind = events && event !== 1 ? `:${event}` : ''
    return bits || kind ? `;${bits + 1}${kind}` : ''
  }
  const functional = (first: number, last: string): Encoded => {
    const rest = suffix()
    return { send: `${ESC}[${first === 1 && !rest ? '' : first}${rest}${last}` }
  }

  const modifier = KITTY_MODIFIERS[key.code]
  if (modifier && /^(Shift|Control|Alt|AltGraph|Meta|OS)$/.test(key.key)) {
    return all ? functional(modifier, 'u') : 'none'
  }
  const typed = isCharacter(key.key)
  if (key.code.startsWith('Numpad')) {
    const pad = KITTY_PAD[key.key]
    if (pad && (all || !typed || mods & 6)) return functional(pad, 'u')
  }
  // F3 has a number here, as its letter is that of the answer about the cursor.
  if (key.key === 'F3') return functional(13, '~')
  const letter = LETTERS[key.key]
  if (letter) {
    const rest = suffix()
    if (!rest && modes.applicationCursor && !key.key.startsWith('F')) return { send: `${ESC}O${letter}` }
    return { send: `${ESC}[${rest ? 1 : ''}${rest}${letter}` }
  }
  const number = KITTY[key.key] === undefined ? NUMBERS[key.key] : undefined
  if (number) return functional(number, '~')
  if (KITTY[key.key]) {
    return all || !key.key.endsWith('Lock') ? functional(KITTY[key.key]!, 'u') : 'none'
  }
  const code = CONTROLS[key.key]
  if (code) {
    // These three stay usable in a shell that a program left without cleaning up.
    if (key.key !== 'Escape' && !all && !mods) {
      return event === 3 ? 'none' : { send: key.key === 'Backspace' ? '\x7f' : String.fromCharCode(code) }
    }
    return functional(code, 'u')
  }
  if (!typed) return 'none'
  // Without the first flag only the kind of event was asked for.
  if (!all && !(mods & 6) && event !== 3) return 'text'

  const plain = plainCharacter(key)
  if (!plain) return 'none'
  let first = String(plain.codePointAt(0))
  if (alternates) {
    const shifted = key.shiftKey && character(key) !== plain ? String(character(key).codePointAt(0)) : ''
    const base = US[key.code]?.[0]
    const other = base && base !== plain ? String(base.codePointAt(0)) : ''
    if (shifted || other) first += `:${shifted}${other ? `:${other}` : ''}`
  }
  let rest = suffix()
  if (all && texts && event !== 3 && !(mods & 14)) {
    rest = `${rest || ';'};${Array.from(key.key, (char) => char.codePointAt(0)).join(':')}`
  }
  return { send: `${ESC}[${first}${rest}u` }
}

/** What a paste sends. */
export function encodePaste(text: string, bracketed: boolean): string {
  // As if typed: Enter is a carriage return.
  const typed = text.replace(/\r?\n/g, '\r')
  if (!bracketed) return typed
  // The text could end the brackets itself and go on as commands.
  return `${ESC}[200~${typed.replaceAll(ESC, '')}${ESC}[201~`
}

export interface Pointer {
  shiftKey: boolean
  altKey: boolean
  ctrlKey: boolean
}

/**
 * What a mouse event sends, or ''. `button` is 0 to 2, 3 for none, and 64 to 67 for the wheel. The cell counts from 0.
 */
export function encodeMouse(
  kind: 'down' | 'up' | 'move',
  button: number,
  col: number,
  row: number,
  pointer: Pointer,
  encoding: Modes['mouseEncoding'],
): string {
  let code = button | (pointer.shiftKey ? 4 : 0) | (pointer.altKey ? 8 : 0) | (pointer.ctrlKey ? 16 : 0)
  if (kind === 'move') code += 32
  if (encoding === 'sgr') return `${ESC}[<${code};${col + 1};${row + 1}${kind === 'up' ? 'm' : 'M'}`
  // The older ways don't say which button it was.
  if (kind === 'up') code |= 3
  const limit = encoding === 'utf8' ? 2015 : 95
  // In the oldest way a byte has a coordinate, but a character over U+007F would become two of them.
  if (col >= limit || row >= limit) return ''
  return `${ESC}[M${String.fromCharCode(code + 32, col + 33, row + 33)}`
}
