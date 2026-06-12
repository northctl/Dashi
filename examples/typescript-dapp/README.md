# Dashi Integration Guide — TypeScript dApp

This guide shows how to sponsor gas fees for your users using Dashi in a TypeScript dApp.

## Prerequisites

- A running Dashi instance (see [Quickstart](../../README.md#quickstart))
- `@mysten/sui` installed in your project

```bash
npm install @mysten/sui
```

## The Flow

```
User action
    │
    ▼
1. Build TransactionKind bytes  (client-side, no gas/sender fields)
    │
    ▼
2. POST /v1/sponsor             → sponsoredTransaction (full TransactionData signed by sponsor)
    │
    ▼
3. User signs TransactionData   (browser wallet: Suiet, Slush, etc.)
    │
    ▼
4. POST /v1/execute             → sponsorshipId, status: "submitted"
    │
    ▼
5. Poll GET /v1/execute/:id     → status: "completed", digest
```

## Complete Example

```typescript
import { SuiClient } from "@mysten/sui/client";
import { Transaction } from "@mysten/sui/transactions";
import { fromBase64, toBase64 } from "@mysten/sui/utils";

const DASHI_URL = "https://your-dashi-instance.example.com";
const DASHI_API_KEY = "your-api-key";
const SUI_RPC = "https://fullnode.mainnet.sui.io:443";

const suiClient = new SuiClient({ url: SUI_RPC });

// ── Step 1: Build TransactionKind ────────────────────────────────────────────
// Set onlyTransactionKind: true — this omits gas and sender fields.
// Dashi fills those in when it wraps the transaction.

async function buildTransactionKind(senderAddress: string): Promise<string> {
  const tx = new Transaction();

  // Example: call a Move function
  tx.moveCall({
    target: "0xPACKAGE::MODULE::FUNCTION",
    arguments: [tx.pure.u64(42)],
  });

  // Or: transfer an object
  // tx.transferObjects([tx.object("0xOBJECT_ID")], senderAddress);

  const kindBytes = await tx.build({ client: suiClient, onlyTransactionKind: true });
  return toBase64(kindBytes);
}

// ── Step 2: Request sponsorship from Dashi ───────────────────────────────────
// Dashi reserves a gas coin and returns a fully-built TransactionData
// with the sponsor's gas payment attached.

async function sponsorTransaction(
  transactionKindBytes: string,
  senderAddress: string
): Promise<{ sponsoredTransaction: string; sponsorshipId: number }> {
  const res = await fetch(`${DASHI_URL}/v1/sponsor`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "X-API-Key": DASHI_API_KEY,
    },
    body: JSON.stringify({ transactionKindBytes, sender: senderAddress }),
  });

  if (!res.ok) {
    const err = await res.json();
    throw new Error(`Sponsorship failed: ${JSON.stringify(err)}`);
  }

  return res.json();
}

// ── Step 3: User signs TransactionData ───────────────────────────────────────
// In a real dApp this happens in the browser wallet (Suiet, Slush, etc.).
// The wallet signs the full TransactionData bytes — not the original kind bytes.

async function signWithWallet(
  sponsoredTransactionBase64: string
): Promise<string> {
  // Browser wallet example (pseudo-code):
  // const { signature } = await wallet.signTransaction({
  //   transaction: Transaction.from(fromBase64(sponsoredTransactionBase64)),
  // });
  // return signature;

  // For testing with a keypair:
  const { Ed25519Keypair } = await import("@mysten/sui/keypairs/ed25519");
  const keypair = Ed25519Keypair.fromSecretKey(/* your 32-byte private key */);
  const txBytes = fromBase64(sponsoredTransactionBase64);
  const { signature } = await keypair.signTransaction(txBytes);
  return signature;
}

// ── Step 4: Submit to Dashi for execution ────────────────────────────────────
// Dashi co-signs with the sponsor key and broadcasts to the Sui network.

async function executeTransaction(
  sponsorshipId: number,
  txBytes: string,
  userSig: string
): Promise<{ sponsorshipId: number; status: string }> {
  const res = await fetch(`${DASHI_URL}/v1/execute`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "X-API-Key": DASHI_API_KEY,
    },
    body: JSON.stringify({ sponsorshipId, txBytes, userSig }),
  });

  if (!res.ok) {
    const err = await res.json();
    throw new Error(`Execution failed: ${JSON.stringify(err)}`);
  }

  return res.json();
}

// ── Step 5: Poll for completion ──────────────────────────────────────────────
// Dashi submits asynchronously. Poll until status is "completed" or "failed".

async function waitForCompletion(
  sponsorshipId: number,
  timeoutMs = 60_000
): Promise<{ status: string; digest?: string }> {
  const deadline = Date.now() + timeoutMs;

  while (Date.now() < deadline) {
    await new Promise((r) => setTimeout(r, 3000));

    const res = await fetch(`${DASHI_URL}/v1/execute/${sponsorshipId}`, {
      headers: { "X-API-Key": DASHI_API_KEY },
    });
    const body = await res.json();

    if (body.status === "completed" || body.status === "failed") {
      return body;
    }
  }

  throw new Error("Timed out waiting for transaction completion");
}

// ── Full flow ────────────────────────────────────────────────────────────────

async function sponsorAndExecute(senderAddress: string) {
  // 1. Build
  const kindBytes = await buildTransactionKind(senderAddress);

  // 2. Sponsor
  const { sponsoredTransaction, sponsorshipId } = await sponsorTransaction(
    kindBytes,
    senderAddress
  );
  console.log(`Sponsorship reserved: ${sponsorshipId}`);

  // 3. Sign (user's wallet)
  const userSig = await signWithWallet(sponsoredTransaction);

  // 4. Execute
  await executeTransaction(sponsorshipId, sponsoredTransaction, userSig);
  console.log("Submitted to network...");

  // 5. Wait
  const result = await waitForCompletion(sponsorshipId);

  if (result.status === "completed") {
    console.log(`✅ Transaction confirmed: ${result.digest}`);
    console.log(`   https://suiscan.xyz/mainnet/tx/${result.digest}`);
  } else {
    throw new Error(`Transaction failed with status: ${result.status}`);
  }

  return result;
}

// Usage:
// const result = await sponsorAndExecute("0xYOUR_WALLET_ADDRESS");
```

## React / Wallet Adapter Example

If you're using `@mysten/dapp-kit`:

```tsx
import { useSignTransaction, useCurrentAccount } from "@mysten/dapp-kit";
import { Transaction } from "@mysten/sui/transactions";
import { fromBase64, toBase64 } from "@mysten/sui/utils";

function SponsoredButton() {
  const account = useCurrentAccount();
  const { mutateAsync: signTransaction } = useSignTransaction();

  async function handleClick() {
    if (!account) return;

    // 1. Build
    const tx = new Transaction();
    tx.moveCall({ target: "0xPACKAGE::MODULE::FUNCTION", arguments: [] });
    const kindBytes = toBase64(
      await tx.build({ onlyTransactionKind: true })
    );

    // 2. Sponsor
    const sponsorRes = await fetch(`${DASHI_URL}/v1/sponsor`, {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-API-Key": DASHI_API_KEY },
      body: JSON.stringify({ transactionKindBytes: kindBytes, sender: account.address }),
    });
    const { sponsoredTransaction, sponsorshipId } = await sponsorRes.json();

    // 3. Sign with connected wallet
    const sponsoredTx = Transaction.from(fromBase64(sponsoredTransaction));
    const { signature } = await signTransaction({ transaction: sponsoredTx });

    // 4. Execute
    await fetch(`${DASHI_URL}/v1/execute`, {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-API-Key": DASHI_API_KEY },
      body: JSON.stringify({ sponsorshipId, txBytes: sponsoredTransaction, userSig: signature }),
    });

    // 5. Poll
    const result = await waitForCompletion(sponsorshipId);
    console.log("Done:", result.digest);
  }

  return <button onClick={handleClick}>Send (gas sponsored)</button>;
}
```

## Error Handling

| HTTP | Meaning | Action |
|------|---------|--------|
| 400  | Invalid request (missing fields, bad base64) | Fix the request |
| 401  | Invalid or missing API key | Check `X-API-Key` header |
| 429  | Rate limit exceeded | Back off and retry |
| 502  | Gas pool unavailable | Retry after a short delay |
| 500  | Internal error | Check Dashi logs |

## Environment Variables

```bash
DASHI_URL=https://your-dashi-instance.example.com
DASHI_API_KEY=your-api-key
```
