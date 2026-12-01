/**
 * Zero-dependency ISO/IEC 18004 QR Code encoder (Byte mode, Error Correction Level M, Versions 1..20).
 *
 * Returns a deterministic `{ version, size, modules, path }` matrix where `modules` is a
 * `size * size` array of 0/1 values and `path` is a single SVG `<path d="...">` string in
 * quiet-zone module coordinates (for safe declarative React SVG rendering without innerHTML).
 */

// Alignment pattern center coordinates for QR Versions 1..20 (ISO/IEC 18004 Table E.1).
const ALIGNMENT_CENTERS = [
  null,
  [], // V1
  [6, 18], // V2
  [6, 22], // V3
  [6, 26], // V4
  [6, 30], // V5
  [6, 34], // V6
  [6, 22, 38], // V7
  [6, 24, 42], // V8
  [6, 26, 46], // V9
  [6, 28, 50], // V10
  [6, 30, 54], // V11
  [6, 32, 58], // V12
  [6, 34, 62], // V13
  [6, 26, 46, 66], // V14
  [6, 26, 48, 70], // V15
  [6, 26, 50, 74], // V16
  [6, 30, 54, 78], // V17
  [6, 30, 56, 82], // V18
  [6, 30, 58, 86], // V19
  [6, 34, 62, 90], // V20
]

// Level M Reed-Solomon block definitions for QR Versions 1..20 (ISO/IEC 18004 Table 9):
// [ecCodewordsPerBlock, group1Blocks, group1DataCodewords, group2Blocks, group2DataCodewords]
const LEVEL_M_BLOCKS = [
  null,
  [10, 1, 16, 0, 0], // V1
  [16, 1, 28, 0, 0], // V2
  [26, 1, 44, 0, 0], // V3
  [18, 2, 32, 0, 0], // V4
  [24, 2, 43, 0, 0], // V5
  [16, 4, 27, 0, 0], // V6
  [18, 4, 31, 0, 0], // V7
  [22, 2, 38, 2, 39], // V8
  [22, 3, 36, 2, 37], // V9
  [26, 4, 43, 1, 44], // V10
  [30, 1, 50, 4, 51], // V11
  [22, 6, 36, 2, 37], // V12
  [22, 8, 37, 1, 38], // V13
  [24, 4, 40, 5, 41], // V14
  [24, 5, 41, 5, 42], // V15
  [28, 7, 45, 3, 46], // V16
  [28, 10, 46, 1, 47], // V17
  [26, 9, 43, 4, 44], // V18
  [26, 3, 44, 11, 45], // V19
  [26, 3, 41, 13, 42], // V20
]

// GF(256) log/exp tables with primitive polynomial x^8 + x^4 + x^3 + x^2 + 1 (0x11d).
const GF_EXP = new Uint8Array(512)
const GF_LOG = new Uint8Array(256)
{
  let value = 1
  for (let i = 0; i < 255; i++) {
    GF_EXP[i] = value
    GF_LOG[value] = i
    value <<= 1
    if (value & 0x100) value ^= 0x11d
  }
  for (let i = 255; i < 512; i++) {
    GF_EXP[i] = GF_EXP[i - 255]
  }
}

function gfMul(a, b) {
  if (a === 0 || b === 0) return 0
  return GF_EXP[GF_LOG[a] + GF_LOG[b]]
}

function rsGeneratorPoly(degree) {
  let poly = new Uint8Array([1])
  for (let i = 0; i < degree; i++) {
    const next = new Uint8Array(poly.length + 1)
    const root = GF_EXP[i]
    for (let j = 0; j < poly.length; j++) {
      next[j] ^= poly[j]
      next[j + 1] ^= gfMul(poly[j], root)
    }
    poly = next
  }
  return poly
}

function rsRemainder(data, ecCount) {
  const gen = rsGeneratorPoly(ecCount)
  const rem = new Uint8Array(ecCount)
  for (let i = 0; i < data.length; i++) {
    const factor = data[i] ^ rem[0]
    rem.copyWithin(0, 1)
    rem[ecCount - 1] = 0
    if (factor !== 0) {
      for (let j = 0; j < ecCount; j++) {
        rem[j] ^= gfMul(gen[j + 1], factor)
      }
    }
  }
  return rem
}

function totalDataCodewords(version) {
  const [, g1Blocks, g1Data, g2Blocks, g2Data] = LEVEL_M_BLOCKS[version]
  return g1Blocks * g1Data + g2Blocks * g2Data
}

function chooseVersion(byteLength) {
  for (let version = 1; version <= 20; version++) {
    const countBits = version <= 9 ? 8 : 16
    const neededBits = 4 + countBits + byteLength * 8
    if (neededBits <= totalDataCodewords(version) * 8) {
      return version
    }
  }
  throw new Error(`QR payload too long (${byteLength} bytes; max supported is ${totalDataCodewords(20) - 3} bytes)`)
}

function buildDataCodewords(bytes, version) {
  const totalBytes = totalDataCodewords(version)
  const countBits = version <= 9 ? 8 : 16
  const bits = []

  const pushBits = (val, len) => {
    for (let i = len - 1; i >= 0; i--) {
      bits.push((val >>> i) & 1)
    }
  }

  // Mode indicator: Byte mode (0100)
  pushBits(0b0100, 4)
  pushBits(bytes.length, countBits)
  for (const byte of bytes) {
    pushBits(byte, 8)
  }

  const maxBits = totalBytes * 8
  // Terminator (up to 4 zero bits)
  const terminator = Math.min(4, maxBits - bits.length)
  pushBits(0, terminator)

  // Pad to byte boundary
  while (bits.length % 8 !== 0) {
    bits.push(0)
  }

  const codewords = new Uint8Array(totalBytes)
  const usedBytes = bits.length / 8
  for (let i = 0; i < usedBytes; i++) {
    let byte = 0
    for (let b = 0; b < 8; b++) {
      byte = (byte << 1) | bits[i * 8 + b]
    }
    codewords[i] = byte
  }

  // Pad codewords alternating 0xEC, 0x11
  for (let i = usedBytes; i < totalBytes; i++) {
    codewords[i] = (i - usedBytes) % 2 === 0 ? 0xec : 0x11
  }
  return codewords
}

function interleaveBlocks(dataCodewords, version) {
  const [ecPerBlock, g1Blocks, g1Data, g2Blocks, g2Data] = LEVEL_M_BLOCKS[version]
  const dataBlocks = []
  const ecBlocks = []
  let offset = 0

  for (let i = 0; i < g1Blocks; i++) {
    const block = dataCodewords.subarray(offset, offset + g1Data)
    offset += g1Data
    dataBlocks.push(block)
    ecBlocks.push(rsRemainder(block, ecPerBlock))
  }
  for (let i = 0; i < g2Blocks; i++) {
    const block = dataCodewords.subarray(offset, offset + g2Data)
    offset += g2Data
    dataBlocks.push(block)
    ecBlocks.push(rsRemainder(block, ecPerBlock))
  }

  const totalBlocks = g1Blocks + g2Blocks
  const maxDataLen = Math.max(g1Data, g2Data)
  const out = new Uint8Array(dataCodewords.length + totalBlocks * ecPerBlock)
  let pos = 0

  for (let i = 0; i < maxDataLen; i++) {
    for (const block of dataBlocks) {
      if (i < block.length) out[pos++] = block[i]
    }
  }
  for (let i = 0; i < ecPerBlock; i++) {
    for (const block of ecBlocks) {
      out[pos++] = block[i]
    }
  }
  return out
}

function createTemplate(version) {
  const size = 17 + 4 * version
  const modules = new Uint8Array(size * size)
  const isFunction = new Uint8Array(size * size)

  const setFunction = (r, c, dark) => {
    if (r < 0 || c < 0 || r >= size || c >= size) return
    const idx = r * size + c
    modules[idx] = dark ? 1 : 0
    isFunction[idx] = 1
  }

  const drawFinder = (top, left) => {
    for (let dr = -1; dr <= 7; dr++) {
      for (let dc = -1; dc <= 7; dc++) {
        const r = top + dr
        const c = left + dc
        if (r < 0 || c < 0 || r >= size || c >= size) continue
        const inOuter = dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6
        const onBorder = dr === 0 || dr === 6 || dc === 0 || dc === 6
        const inCenter = dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4
        setFunction(r, c, inOuter && (onBorder || inCenter))
      }
    }
  }

  drawFinder(0, 0)
  drawFinder(0, size - 7)
  drawFinder(size - 7, 0)

  // Timing patterns
  for (let i = 8; i < size - 8; i++) {
    setFunction(6, i, i % 2 === 0)
    setFunction(i, 6, i % 2 === 0)
  }

  // Alignment patterns
  const centers = ALIGNMENT_CENTERS[version]
  for (let i = 0; i < centers.length; i++) {
    for (let j = 0; j < centers.length; j++) {
      if ((i === 0 && j === 0) || (i === 0 && j === centers.length - 1) || (i === centers.length - 1 && j === 0)) {
        continue
      }
      const cr = centers[i]
      const cc = centers[j]
      for (let dr = -2; dr <= 2; dr++) {
        for (let dc = -2; dc <= 2; dc++) {
          const dist = Math.max(Math.abs(dr), Math.abs(dc))
          setFunction(cr + dr, cc + dc, dist !== 1)
        }
      }
    }
  }

  // Reserve format information strips + dark module
  for (let i = 0; i <= 8; i++) {
    if (i !== 6) {
      setFunction(8, i, false)
      setFunction(i, 8, false)
    }
  }
  for (let i = 0; i < 8; i++) {
    setFunction(8, size - 1 - i, false)
  }
  for (let i = 0; i < 7; i++) {
    setFunction(size - 1 - i, 8, false)
  }
  setFunction(size - 8, 8, true) // Dark module

  // Version information (Versions >= 7)
  if (version >= 7) {
    let rem = version
    for (let i = 0; i < 12; i++) {
      rem = (rem << 1) ^ ((rem >>> 11) * 0x1f25)
    }
    const versionBits = (version << 12) | rem
    for (let i = 0; i < 18; i++) {
      const dark = ((versionBits >>> i) & 1) !== 0
      const a = size - 11 + (i % 3)
      const b = Math.floor(i / 3)
      setFunction(a, b, dark)
      setFunction(b, a, dark)
    }
  }

  return { size, modules, isFunction }
}

function placeCodewords(size, modules, isFunction, codewords) {
  let bitIndex = 0
  const totalBits = codewords.length * 8

  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5
    const upward = ((right + 1) & 2) === 0
    for (let vert = 0; vert < size; vert++) {
      const r = upward ? size - 1 - vert : vert
      for (let j = 0; j < 2; j++) {
        const c = right - j
        const idx = r * size + c
        if (isFunction[idx]) continue
        let dark = 0
        if (bitIndex < totalBits) {
          dark = (codewords[bitIndex >>> 3] >>> (7 - (bitIndex & 7))) & 1
          bitIndex++
        }
        modules[idx] = dark
      }
    }
  }
}

function maskCondition(mask, r, c) {
  switch (mask) {
    case 0: return (r + c) % 2 === 0
    case 1: return r % 2 === 0
    case 2: return c % 3 === 0
    case 3: return (r + c) % 3 === 0
    case 4: return (Math.floor(r / 2) + Math.floor(c / 3)) % 2 === 0
    case 5: return ((r * c) % 2) + ((r * c) % 3) === 0
    case 6: return (((r * c) % 2) + ((r * c) % 3)) % 2 === 0
    case 7: return (((r + c) % 2) + ((r * c) % 3)) % 2 === 0
    default: return false
  }
}

function drawFormatBits(size, modules, mask) {
  // Error correction level M format bits = 00
  const data = (0b00 << 3) | mask
  let rem = data
  for (let i = 0; i < 10; i++) {
    rem = (rem << 1) ^ ((rem >>> 9) * 0x537)
  }
  const bits = ((data << 10) | rem) ^ 0x5412

  // First copy: around top-left finder
  for (let i = 0; i <= 5; i++) modules[i * size + 8] = (bits >>> i) & 1
  modules[7 * size + 8] = (bits >>> 6) & 1
  modules[8 * size + 8] = (bits >>> 7) & 1
  modules[8 * size + 7] = (bits >>> 8) & 1
  for (let i = 9; i < 15; i++) modules[8 * size + (14 - i)] = (bits >>> i) & 1

  // Second copy: top-right and bottom-left
  for (let i = 0; i < 8; i++) modules[8 * size + (size - 1 - i)] = (bits >>> i) & 1
  for (let i = 8; i < 15; i++) modules[(size - 15 + i) * size + 8] = (bits >>> i) & 1
}

function penaltyScore(size, modules) {
  let score = 0

  // Rule 1: Adjacent modules in row/column of same color
  for (let r = 0; r < size; r++) {
    let runColor = modules[r * size]
    let runLen = 1
    for (let c = 1; c < size; c++) {
      const color = modules[r * size + c]
      if (color === runColor) {
        runLen++
      } else {
        if (runLen >= 5) score += 3 + (runLen - 5)
        runColor = color
        runLen = 1
      }
    }
    if (runLen >= 5) score += 3 + (runLen - 5)
  }
  for (let c = 0; c < size; c++) {
    let runColor = modules[c]
    let runLen = 1
    for (let r = 1; r < size; r++) {
      const color = modules[r * size + c]
      if (color === runColor) {
        runLen++
      } else {
        if (runLen >= 5) score += 3 + (runLen - 5)
        runColor = color
        runLen = 1
      }
    }
    if (runLen >= 5) score += 3 + (runLen - 5)
  }

  // Rule 2: 2x2 blocks of same color
  for (let r = 0; r < size - 1; r++) {
    for (let c = 0; c < size - 1; c++) {
      const color = modules[r * size + c]
      if (
        color === modules[r * size + c + 1] &&
        color === modules[(r + 1) * size + c] &&
        color === modules[(r + 1) * size + c + 1]
      ) {
        score += 3
      }
    }
  }

  // Rule 3: Finder-like 1:1:3:1:1 patterns with 4 light modules on either side
  const checkPattern = (getVal) => {
    for (let i = 0; i <= size - 11; i++) {
      const a =
        getVal(i) === 1 && getVal(i + 1) === 0 && getVal(i + 2) === 1 &&
        getVal(i + 3) === 1 && getVal(i + 4) === 1 && getVal(i + 5) === 0 &&
        getVal(i + 6) === 1 && getVal(i + 7) === 0 && getVal(i + 8) === 0 &&
        getVal(i + 9) === 0 && getVal(i + 10) === 0
      const b =
        getVal(i) === 0 && getVal(i + 1) === 0 && getVal(i + 2) === 0 &&
        getVal(i + 3) === 0 && getVal(i + 4) === 1 && getVal(i + 5) === 0 &&
        getVal(i + 6) === 1 && getVal(i + 7) === 1 && getVal(i + 8) === 1 &&
        getVal(i + 9) === 0 && getVal(i + 10) === 1
      if (a || b) score += 40
    }
  }
  for (let r = 0; r < size; r++) {
    checkPattern((c) => modules[r * size + c])
  }
  for (let c = 0; c < size; c++) {
    checkPattern((r) => modules[r * size + c])
  }

  // Rule 4: Dark/light balance
  let darkCount = 0
  for (let i = 0; i < modules.length; i++) darkCount += modules[i]
  const total = size * size
  const k = Math.floor(Math.abs(darkCount * 20 - total * 10) / total)
  score += k * 10

  return score
}

function buildSvgPath(size, modules, quietZone = 4) {
  const parts = []
  for (let r = 0; r < size; r++) {
    let c = 0
    while (c < size) {
      if (!modules[r * size + c]) {
        c++
        continue
      }
      const start = c
      while (c < size && modules[r * size + c]) c++
      const len = c - start
      parts.push(`M${start + quietZone} ${r + quietZone}h${len}v1h-${len}z`)
    }
  }
  return parts.join('')
}

/**
 * Encode a UTF-8 string into a QR Code (Level M).
 * @param {string} text
 * @param {{ quietZone?: number }} [options]
 */
export function encodeQRCode(text, options = {}) {
  if (typeof text !== 'string' || text.length === 0) {
    throw new Error('QR payload must be a non-empty string')
  }
  const quietZone = Number.isInteger(options.quietZone) && options.quietZone >= 0 ? options.quietZone : 4
  const bytes = new TextEncoder().encode(text)
  const version = chooseVersion(bytes.length)
  const dataCodewords = buildDataCodewords(bytes, version)
  const allCodewords = interleaveBlocks(dataCodewords, version)
  const { size, modules: baseModules, isFunction } = createTemplate(version)
  placeCodewords(size, baseModules, isFunction, allCodewords)

  let bestMask = 0
  let bestScore = Infinity
  let bestModules = null

  for (let mask = 0; mask < 8; mask++) {
    const candidate = new Uint8Array(baseModules)
    for (let r = 0; r < size; r++) {
      for (let c = 0; c < size; c++) {
        const idx = r * size + c
        if (!isFunction[idx] && maskCondition(mask, r, c)) {
          candidate[idx] ^= 1
        }
      }
    }
    drawFormatBits(size, candidate, mask)
    const score = penaltyScore(size, candidate)
    if (score < bestScore) {
      bestScore = score
      bestMask = mask
      bestModules = candidate
    }
  }

  return {
    version,
    mask: bestMask,
    size,
    quietZone,
    viewBoxSize: size + quietZone * 2,
    modules: Array.from(bestModules),
    path: buildSvgPath(size, bestModules, quietZone),
  }
}
