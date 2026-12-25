package functions

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Accesses are the access rules, the default first.
var Accesses = []string{"user", "key", "public"}

const contextTypes = `// The types of edge functions, written by baseveo functions new. Keep this file in git.

/** What a function learns about its call. */
export interface FunctionContext {
  /** Who is signed in, checked by the platform; null for a call without a user. */
  user: {
    id: string
    role: string
    aal: string
    is_anonymous: boolean
    user_metadata: Record<string, unknown>
    app_metadata: Record<string, unknown>
  } | null
  /** What made the call: a client, an asynchronous call, a schedule or the database. */
  trigger: 'request' | 'async' | 'schedule' | 'event'
  requestId: string
  executionId: string
  version: number
  /** The minute that a schedule meant, in ISO 8601. */
  scheduledFor?: string
  /** Keeps the function running after its answer, until the promise is over. */
  waitUntil(promise: Promise<unknown>): void
}
`

const userTemplate = `import type { FunctionContext } from '../_shared/baseveo.ts'

// A global variable stays for the next call, which may be another user's: never keep a user's data in one.
export default async (request: Request, context: FunctionContext): Promise<Response> => {
  return Response.json({ message: ` + "`Hello ${context.user?.id ?? 'visitor'}`" + ` })
}
`

const publicTemplate = `import type { FunctionContext } from '../_shared/baseveo.ts'

// Anyone can call this function. It must prove by itself who calls: here with a signature of the
// body, as most webhooks do. Set the key with: baseveo functions secrets set NAME WEBHOOK_SECRET
export default async (request: Request, _context: FunctionContext): Promise<Response> => {
  const secret = Deno.env.get('WEBHOOK_SECRET')
  if (!secret) return new Response('WEBHOOK_SECRET is not set', { status: 500 })
  const body = await request.arrayBuffer()
  const signature = request.headers.get('x-signature') ?? ''
  if (!/^[0-9a-f]{64}$/.test(signature)) return new Response('wrong signature', { status: 401 })
  const key = await crypto.subtle.importKey('raw', new TextEncoder().encode(secret), { name: 'HMAC', hash: 'SHA-256' }, false, ['verify'])
  if (!(await crypto.subtle.verify('HMAC', key, Uint8Array.fromHex(signature), body))) {
    return new Response('wrong signature', { status: 401 })
  }
  return Response.json({ received: body.byteLength })
}
`

// Create writes a new function under root and returns the path of its first file.
func Create(root, name, access string) (string, error) {
	if err := CheckName(name); err != nil {
		return "", err
	}
	if !slices.Contains(Accesses, access) {
		return "", fmt.Errorf("unknown access %q: use one of %s", access, strings.Join(Accesses, ", "))
	}
	folder := filepath.Join(root, filepath.FromSlash(Folder))
	settings, err := json.MarshalIndent(map[string]string{"access": access}, "", "  ")
	if err != nil {
		return "", err
	}
	code := userTemplate
	if access == "public" {
		code = strings.ReplaceAll(publicTemplate, "NAME", name)
	}
	if err := os.MkdirAll(filepath.Join(folder, sharedFolder), 0o755); err != nil { //nolint:gosec // committed and shared, not secret
		return "", fmt.Errorf("create %s: %w", Folder, err)
	}
	if err := os.Mkdir(filepath.Join(folder, name), 0o755); errors.Is(err, fs.ErrExist) { //nolint:gosec // as above
		return "", fmt.Errorf("%s/%s already exists", Folder, name)
	} else if err != nil {
		return "", fmt.Errorf("create %s/%s: %w", Folder, name, err)
	}
	types := filepath.Join(folder, sharedFolder, "baseveo.ts")
	if _, err := os.Stat(types); errors.Is(err, fs.ErrNotExist) {
		if err := os.WriteFile(types, []byte(contextTypes), 0o644); err != nil { //nolint:gosec // as above
			return "", fmt.Errorf("write %s: %w", types, err)
		}
	}
	for file, content := range map[string][]byte{"index.ts": []byte(code), settingsFile: append(settings, '\n')} {
		if err := os.WriteFile(filepath.Join(folder, name, file), content, 0o644); err != nil { //nolint:gosec // as above
			return "", fmt.Errorf("write %s: %w", file, err)
		}
	}
	return Folder + "/" + name + "/index.ts", nil
}
