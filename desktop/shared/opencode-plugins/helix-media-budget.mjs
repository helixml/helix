const MEDIA_BUDGET_BYTES = 6 * 1024 * 1024
const DATA_URL = /^data:([^;,]+)(?:;[^,]*)?,/i

function configuredInputModalities() {
  const raw = process.env.OPENCODE_CONFIG_CONTENT
  if (typeof raw !== "string" || raw.trim() === "") return null
  try {
    const cfg = JSON.parse(raw)
    if (typeof cfg?.model !== "string") return null
    const slash = cfg.model.indexOf("/")
    if (slash <= 0) return null
    const providerID = cfg.model.slice(0, slash)
    const modelID = cfg.model.slice(slash + 1)
    const input = cfg.provider?.[providerID]?.models?.[modelID]?.modalities?.input
    if (!Array.isArray(input) || input.length === 0) return null
    return new Set(input.filter((m) => typeof m === "string").map((m) => m.toLowerCase()))
  } catch {
    return null
  }
}

function attachmentMime(attachment) {
  if (typeof attachment?.url === "string") {
    const match = DATA_URL.exec(attachment.url)
    if (match) return match[1].trim().toLowerCase()
  }
  if (typeof attachment?.mime === "string") {
    return attachment.mime.split(";")[0].trim().toLowerCase()
  }
  return ""
}

function isUnsupportedAttachmentMime(mime) {
  return mime !== "" && !mime.startsWith("text/") && !mime.startsWith("image/")
}

function shellSingleQuote(value) {
  return `'${value.replace(/'/g, `'\\''`)}'`
}

function pdfOmittedMarker(filePath, fileLabel) {
  if (filePath) {
    return `[PDF attachment omitted: native PDF attachments are not supported by this model endpoint; extract text with \`pdftotext ${shellSingleQuote(filePath)} -\` instead. Source: ${JSON.stringify(filePath)}.]`
  }
  const suffix = fileLabel ? ` File: ${JSON.stringify(fileLabel)}.` : ""
  return `[PDF attachment omitted: native PDF attachments are not supported by this model endpoint; extract text with \`pdftotext\` instead.${suffix}]`
}

function unsupportedBinaryMarker(mime, sourceSuffix) {
  return `[Attachment omitted (${mime}): this model endpoint does not accept ${mime} attachments; inspect or convert the file with shell tools instead.${sourceSuffix}]`
}

function toTextPart(part, text) {
  const next = { type: "text", text }
  if (part.id !== undefined) next.id = part.id
  if (part.sessionID !== undefined) next.sessionID = part.sessionID
  if (part.messageID !== undefined) next.messageID = part.messageID
  return next
}

export default async function helixMediaBudget() {
  return {
    "experimental.chat.messages.transform": async (_input, output) => {
      const inputModalities = configuredInputModalities()
      const allowsImages = inputModalities === null || inputModalities.has("image")
      const seen = new Set()
      let used = 0

      function checkImage(url, isData, suffix) {
        if (!allowsImages) {
          return `[Image attachment omitted: this model does not accept image input.${suffix}]`
        }
        if (!isData) return null
        if (seen.has(url)) {
          return `[Image attachment omitted: duplicate of a newer image.${suffix}]`
        }
        seen.add(url)
        if (used + url.length > MEDIA_BUDGET_BYTES) {
          return `[Image attachment omitted: aggregate image budget exceeded.${suffix}]`
        }
        used += url.length
        return null
      }

      if (!Array.isArray(output?.messages)) return

      for (let messageIndex = output.messages.length - 1; messageIndex >= 0; messageIndex--) {
        const parts = output.messages[messageIndex].parts
        if (!Array.isArray(parts)) continue

        for (let partIndex = parts.length - 1; partIndex >= 0; partIndex--) {
          const part = parts[partIndex]
          if (!part) continue

          if (part.type === "file" && typeof part.url === "string" && !/^file:/i.test(part.url)) {
            const isData = DATA_URL.test(part.url)
            const mime = attachmentMime(part)
            const fileLabel = typeof part.filename === "string" && part.filename !== "" ? part.filename : null
            const fileSuffix = fileLabel ? ` File: ${JSON.stringify(fileLabel)}.` : ""
            let marker = null

            if (mime === "application/pdf") {
              marker = pdfOmittedMarker(null, fileLabel)
            } else if (mime.startsWith("image/")) {
              marker = checkImage(part.url, isData, fileSuffix)
            } else if (isData && isUnsupportedAttachmentMime(mime)) {
              marker = unsupportedBinaryMarker(mime, fileSuffix)
            }

            if (marker) {
              parts[partIndex] = toTextPart(part, marker)
            }
            continue
          }

          if (part.type !== "tool" || part.state?.status !== "completed" || !Array.isArray(part.state.attachments)) {
            continue
          }

          const markers = []
          const filePath = typeof part.state.input?.filePath === "string" ? part.state.input.filePath : null
          const source = filePath ? ` Source: ${JSON.stringify(filePath)}.` : ""

          for (let attachmentIndex = part.state.attachments.length - 1; attachmentIndex >= 0; attachmentIndex--) {
            const attachment = part.state.attachments[attachmentIndex]
            const mime = attachmentMime(attachment)
            const isData = typeof attachment?.url === "string" && DATA_URL.test(attachment.url)
            let marker = null

            if (mime === "application/pdf") {
              marker = pdfOmittedMarker(filePath, typeof attachment?.filename === "string" ? attachment.filename : null)
            } else if (mime.startsWith("image/")) {
              marker = checkImage(attachment?.url, isData, source)
            } else if (isData && isUnsupportedAttachmentMime(mime)) {
              marker = unsupportedBinaryMarker(mime, source)
            }

            if (!marker) continue

            part.state.attachments.splice(attachmentIndex, 1)
            markers.push(marker)
          }
          if (markers.length > 0) {
            markers.reverse()
            const base = typeof part.state.output === "string" ? part.state.output : ""
            part.state.output = base ? `${base}\n${markers.join("\n")}` : markers.join("\n")
          }
        }
      }
    },
  }
}
