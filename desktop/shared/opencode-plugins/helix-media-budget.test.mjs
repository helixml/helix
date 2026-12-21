import assert from "node:assert/strict"
import test from "node:test"

import helixMediaBudget from "./helix-media-budget.mjs"

function withOpenCodeConfig(cfg, fn) {
  const prev = process.env.OPENCODE_CONFIG_CONTENT
  if (cfg === undefined) {
    delete process.env.OPENCODE_CONFIG_CONTENT
  } else {
    process.env.OPENCODE_CONFIG_CONTENT = typeof cfg === "string" ? cfg : JSON.stringify(cfg)
  }
  return Promise.resolve()
    .then(fn)
    .finally(() => {
      if (prev === undefined) {
        delete process.env.OPENCODE_CONFIG_CONTENT
      } else {
        process.env.OPENCODE_CONFIG_CONTENT = prev
      }
    })
}

test("keeps newest images within budget and removes older duplicates and overflow", async () => {
  await withOpenCodeConfig(undefined, async () => {
    const newest = "data:image/png;base64,bmV3ZXN0"
    const oversized = `data:image/png;base64,${"A".repeat(6 * 1024 * 1024)}`
    const oldState = {
      status: "completed",
      input: { filePath: "/tmp/older.png" },
      output: "old output",
      attachments: [
        { mime: "text/plain", url: "data:text/plain;base64,dGV4dA==" },
        { mime: "image/png", url: newest },
        { mime: "image/png", url: oversized },
      ],
    }
    const newState = {
      status: "completed",
      output: "new output",
      attachments: [{ mime: "image/png", url: newest }],
    }
    const output = {
      messages: [
        { info: {}, parts: [{ type: "tool", state: oldState }] },
        { info: {}, parts: [{ type: "tool", state: newState }] },
      ],
    }

    const plugin = await helixMediaBudget()
    await plugin["experimental.chat.messages.transform"]({}, output)

    assert.deepEqual(newState.attachments, [{ mime: "image/png", url: newest }])
    assert.deepEqual(oldState.attachments, [{ mime: "text/plain", url: "data:text/plain;base64,dGV4dA==" }])
    assert.match(oldState.output, /duplicate of a newer image/)
    assert.match(oldState.output, /aggregate image budget exceeded/)
    assert.match(oldState.output, /Source: "\/tmp\/older\.png"/)
    // Markers appear in original attachment order (duplicate first, overflow second).
    assert.ok(oldState.output.indexOf("duplicate") < oldState.output.indexOf("budget exceeded"))
  })
})

test("strips PDF tool attachments (including uppercase data URLs) and handles undefined output", async () => {
  await withOpenCodeConfig(
    {
      model: "helix/pe_1/glm-5.3-flash",
      provider: {
        helix: {
          models: {
            "pe_1/glm-5.3-flash": {
              modalities: { input: ["text", "image"], output: ["text"] },
            },
          },
        },
      },
    },
    async () => {
      const readState = {
        status: "completed",
        input: { filePath: "/home/retro/work/incoming/CV.pdf" },
        attachments: [
          {
            mime: "application/pdf",
            filename: "document.pdf",
            url: "DATA:APPLICATION/PDF;BASE64,JVBERi0xLjc=",
          },
        ],
      }
      const output = {
        messages: [{ info: {}, parts: [{ type: "tool", state: readState }] }],
      }

      const plugin = await helixMediaBudget()
      await plugin["experimental.chat.messages.transform"]({}, output)

      assert.deepEqual(readState.attachments, [])
      assert.doesNotMatch(readState.output, /^undefined/)
      assert.match(readState.output, /^\[PDF attachment omitted/)
      assert.match(readState.output, /pdftotext '\/home\/retro\/work\/incoming\/CV\.pdf' -/)
    },
  )
})

test("POSIX single-quotes untrusted PDF filenames in pdftotext hint to prevent command substitution", async () => {
  await withOpenCodeConfig(undefined, async () => {
    const readState = {
      status: "completed",
      input: { filePath: "/home/retro/work/incoming/$(env)'O`id`.pdf" },
      output: "PDF read successfully",
      attachments: [{ mime: "application/pdf", url: "data:application/pdf;base64,JVBERi0=" }],
    }
    const output = {
      messages: [{ info: {}, parts: [{ type: "tool", state: readState }] }],
    }

    const plugin = await helixMediaBudget()
    await plugin["experimental.chat.messages.transform"]({}, output)

    assert.deepEqual(readState.attachments, [])
    assert.ok(readState.output.includes("pdftotext '/home/retro/work/incoming/$(env)'\\''O`id`.pdf' -"))
  })
})

test("strips unsupported binary tool attachments in original order while keeping text", async () => {
  await withOpenCodeConfig(undefined, async () => {
    const readState = {
      status: "completed",
      input: { filePath: "/tmp/clip.mp3" },
      output: "Read completed",
      attachments: [
        { mime: "audio/mpeg", url: "data:audio/mpeg;base64,SUQz" },
        { mime: "video/mp4", url: "data:video/mp4;base64,AAAA" },
        { mime: "application/zip", url: "data:application/zip;base64,UEsD" },
        { mime: "font/woff2", url: "data:font/woff2;base64,d09GMg==" },
        { mime: "text/csv", url: "data:text/csv;base64,YSxiCg==" },
      ],
    }
    const output = {
      messages: [{ info: {}, parts: [{ type: "tool", state: readState }] }],
    }

    const plugin = await helixMediaBudget()
    await plugin["experimental.chat.messages.transform"]({}, output)

    assert.deepEqual(readState.attachments, [{ mime: "text/csv", url: "data:text/csv;base64,YSxiCg==" }])
    assert.match(readState.output, /Attachment omitted \(audio\/mpeg\)/)
    assert.match(readState.output, /Attachment omitted \(video\/mp4\)/)
    assert.match(readState.output, /Attachment omitted \(application\/zip\)/)
    assert.match(readState.output, /Attachment omitted \(font\/woff2\)/)
    assert.ok(readState.output.indexOf("audio/mpeg") < readState.output.indexOf("video/mp4"))
    assert.ok(readState.output.indexOf("video/mp4") < readState.output.indexOf("application/zip"))
  })
})

test("strips all image attachments (base64, svg, parameterized, remote) when configured model is text-only", async () => {
  await withOpenCodeConfig(
    {
      model: "helix/bunker/glm-5.1",
      provider: {
        helix: {
          models: {
            "bunker/glm-5.1": {
              modalities: { input: ["text"], output: ["text"] },
            },
          },
        },
      },
    },
    async () => {
      const readState = {
        status: "completed",
        input: { filePath: "/tmp/shot.png" },
        output: "Image read successfully",
        attachments: [
          { mime: "image/png", url: "data:image/png;charset=utf-8;base64,iVBORw0KGgo=" },
          { mime: "image/svg+xml", url: "data:image/svg+xml;utf8,<svg></svg>" },
          { mime: "image/jpeg", url: "https://example.com/photo.jpg" },
        ],
      }
      const userImagePart = {
        id: "prt_img",
        type: "file",
        mime: "image/png",
        filename: "diagram.png",
        url: "data:image/png;base64,iVBORw0KGgo=",
      }
      const output = {
        messages: [
          { info: {}, parts: [userImagePart] },
          { info: {}, parts: [{ type: "tool", state: readState }] },
        ],
      }

      const plugin = await helixMediaBudget()
      await plugin["experimental.chat.messages.transform"]({}, output)

      assert.deepEqual(readState.attachments, [])
      assert.equal(readState.output.split("does not accept image input").length - 1, 3)
      assert.equal(output.messages[0].parts[0].type, "text")
      assert.match(output.messages[0].parts[0].text, /does not accept image input/)
      assert.match(output.messages[0].parts[0].text, /File: "diagram\.png"/)
    },
  )
})

test("enforces media budget on non-base64 and parameterized image data URLs and direct file parts", async () => {
  await withOpenCodeConfig(undefined, async () => {
    const oversizedSVG = `data:image/svg+xml;utf8,<svg>${"A".repeat(6 * 1024 * 1024)}</svg>`
    const parameterized = "data:image/png;charset=utf-8;base64,iVBORw0KGgo="
    const readState = {
      status: "completed",
      input: { filePath: "/tmp/big.svg" },
      output: "Read",
      attachments: [
        { mime: "image/png", url: parameterized },
        { mime: "image/svg+xml", url: oversizedSVG },
      ],
    }
    const output = {
      messages: [
        { info: {}, parts: [{ type: "file", mime: "image/png", filename: "dup.png", url: parameterized }] },
        { info: {}, parts: [{ type: "tool", state: readState }] },
      ],
    }

    const plugin = await helixMediaBudget()
    await plugin["experimental.chat.messages.transform"]({}, output)

    assert.deepEqual(readState.attachments, [{ mime: "image/png", url: parameterized }])
    assert.match(readState.output, /aggregate image budget exceeded/)
    assert.equal(output.messages[0].parts[0].type, "text")
    assert.match(output.messages[0].parts[0].text, /duplicate of a newer image/)
  })
})

test("replaces inline data-URL PDF file parts while preserving workspace file:// references", async () => {
  await withOpenCodeConfig(undefined, async () => {
    const workspaceRef = { type: "file", mime: "application/pdf", url: "file:///home/retro/work/spec.pdf" }
    const inlinePDF = {
      id: "prt_1",
      sessionID: "ses_1",
      messageID: "msg_1",
      type: "file",
      mime: "application/pdf",
      filename: "CV.pdf",
      url: "data:application/pdf;base64,JVBERi0xLjc=",
    }
    const output = {
      messages: [
        {
          info: {},
          parts: [
            workspaceRef,
            inlinePDF,
            { type: "file", mime: "application/pdf", filename: "remote.pdf", url: "https://example.com/remote.pdf" },
          ],
        },
      ],
    }

    const plugin = await helixMediaBudget()
    await plugin["experimental.chat.messages.transform"]({}, output)

    assert.deepEqual(output.messages[0].parts[0], workspaceRef)
    assert.equal(output.messages[0].parts[1].type, "text")
    assert.equal(output.messages[0].parts[1].id, "prt_1")
    assert.match(output.messages[0].parts[1].text, /PDF attachment omitted/)
    assert.match(output.messages[0].parts[1].text, /File: "CV\.pdf"/)
    assert.equal(output.messages[0].parts[2].type, "text")
    assert.match(output.messages[0].parts[2].text, /PDF attachment omitted/)
    assert.match(output.messages[0].parts[2].text, /File: "remote\.pdf"/)
  })
})
