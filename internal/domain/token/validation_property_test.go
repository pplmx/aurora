package token

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

func zeroAddress() PublicKey {
	return PublicKey(make([]byte, ed25519.PublicKeySize))
}

// nearZeroAddress is a syntactically valid 32-byte key with exactly one
// non-zero byte: the narrowest non-zero address. Only the all-zero key may be
// rejected, so this input catches a check that tests a prefix or a summary
// byte instead of every byte.
func nearZeroAddress(t *rapid.T, label string) PublicKey {
	key := make([]byte, ed25519.PublicKeySize)
	position := rapid.IntRange(0, len(key)-1).Draw(t, label+"Position")
	key[position] = byte(rapid.IntRange(1, 255).Draw(t, label+"Byte"))
	return PublicKey(key)
}

func amountIs(balance *Amount, want int64) bool {
	return balance != nil && balance.Int64() == want
}

// TestZeroAddressOwnershipRules pins B085/B086: CreateToken rejects only the
// all-zero owner with ErrZeroOwner, while mint/transfer reject only the
// all-zero recipient with ErrTransferToZero; a near-zero address is accepted
// and the rejected call leaves no token, supply or balance change behind.
func TestZeroAddressOwnershipRules(t *testing.T) {
	var symbols atomic.Uint64
	rapid.Check(t, func(t *rapid.T) {
		repo := NewMockRepository()
		service := newTestService(repo, NewMockEventStore())

		owner, ownerPriv := generatedTokenKeyPair(t, "owner")
		ownerIsZero := rapid.Bool().Draw(t, "ownerIsZero")
		if ownerIsZero {
			owner = zeroAddress()
		}
		initial := rapid.Int64Range(100, 1_000_000).Draw(t, "initialSupply")
		symbol := TokenID(fmt.Sprintf("Z%06d", symbols.Add(1)))

		_, err := service.CreateToken(&CreateTokenRequest{
			Name:        "Zero address property",
			Symbol:      string(symbol),
			TotalSupply: NewAmount(initial),
			Owner:       owner,
		})
		if ownerIsZero {
			if !errors.Is(err, ErrZeroOwner) {
				t.Fatalf("CreateToken with the all-zero owner = %v, want ErrZeroOwner", err)
			}
			stored, getErr := repo.GetToken(symbol)
			if getErr != nil {
				t.Fatalf("read rejected token: %v", getErr)
			}
			if stored != nil {
				t.Fatal("a rejected zero-owner create must not store the token")
			}
			if balance, balErr := repo.GetAccountBalance(symbol, owner); balErr != nil || !amountIs(balance, 0) {
				t.Fatalf("a rejected zero-owner create must not fund the zero address, got %v (err %v)", balance, balErr)
			}
			return
		}

		if err != nil {
			t.Fatalf("CreateToken with a generated non-zero owner: %v", err)
		}
		if balance, balErr := repo.GetAccountBalance(symbol, owner); balErr != nil || !amountIs(balance, initial) {
			t.Fatalf("owner balance = %v (err %v), want %d", balance, balErr, initial)
		}

		// The all-zero key is the only rejected owner: a near-zero key must be
		// accepted under a second symbol.
		nearZeroSymbol := TokenID(fmt.Sprintf("N%06d", symbols.Add(1)))
		if _, err := service.CreateToken(&CreateTokenRequest{
			Name:        "Near zero owner",
			Symbol:      string(nearZeroSymbol),
			TotalSupply: NewAmount(initial),
			Owner:       nearZeroAddress(t, "nearZeroOwner"),
		}); err != nil {
			t.Fatalf("CreateToken with a near-zero owner: %v", err)
		}

		mintAmount := rapid.Int64Range(1, initial/2).Draw(t, "mintAmount")
		recipient := nearZeroAddress(t, "recipient")
		recipientIsZero := rapid.Bool().Draw(t, "recipientIsZero")
		if recipientIsZero {
			recipient = zeroAddress()
		}
		_, err = service.Mint(&MintRequest{
			TokenID: symbol, To: recipient, Amount: NewAmount(mintAmount), PrivateKey: ownerPriv,
		})
		if recipientIsZero {
			if !errors.Is(err, ErrTransferToZero) {
				t.Fatalf("Mint to the all-zero recipient = %v, want ErrTransferToZero", err)
			}
			info, infoErr := repo.GetToken(symbol)
			if infoErr != nil {
				t.Fatalf("read token after rejected mint: %v", infoErr)
			}
			if info.TotalSupply().Int64() != initial {
				t.Fatalf("rejected mint changed supply to %d, want %d", info.TotalSupply().Int64(), initial)
			}
			if balance, balErr := repo.GetAccountBalance(symbol, recipient); balErr != nil || !amountIs(balance, 0) {
				t.Fatalf("rejected mint credited the zero address: %v (err %v)", balance, balErr)
			}
		} else {
			if err != nil {
				t.Fatalf("Mint to a generated near-zero recipient: %v", err)
			}
			if balance, balErr := repo.GetAccountBalance(symbol, recipient); balErr != nil || !amountIs(balance, mintAmount) {
				t.Fatalf("recipient balance = %v (err %v), want %d", balance, balErr, mintAmount)
			}
		}

		transferAmount := rapid.Int64Range(1, initial/2).Draw(t, "transferAmount")
		transferTo := nearZeroAddress(t, "transferTo")
		transferIsZero := rapid.Bool().Draw(t, "transferIsZero")
		if transferIsZero {
			transferTo = zeroAddress()
		}
		// The mint may have credited this exact address (transferTo can equal
		// recipient), and it credited the owner when recipient==owner. Read both
		// balances after the mint instead of assuming owner==initial, so a
		// self/overlapping generated address cannot make the expectation wrong.
		ownerBeforeAmount, err := repo.GetAccountBalance(symbol, owner)
		if err != nil {
			t.Fatalf("read owner balance before transfer: %v", err)
		}
		ownerBefore := ownerBeforeAmount.Int64()
		transferToBeforeAmount, err := repo.GetAccountBalance(symbol, transferTo)
		if err != nil {
			t.Fatalf("read transfer recipient balance before transfer: %v", err)
		}
		transferToBefore := transferToBeforeAmount.Int64()
		_, err = service.Transfer(&TransferRequest{
			TokenID: symbol, From: owner, To: transferTo, Amount: NewAmount(transferAmount), PrivateKey: ownerPriv,
		})
		if transferIsZero {
			if !errors.Is(err, ErrTransferToZero) {
				t.Fatalf("Transfer to the all-zero recipient = %v, want ErrTransferToZero", err)
			}
			if balance, balErr := repo.GetAccountBalance(symbol, owner); balErr != nil || !amountIs(balance, ownerBefore) {
				t.Fatalf("rejected transfer changed the sender balance: %v (err %v)", balance, balErr)
			}
			if balance, balErr := repo.GetAccountBalance(symbol, transferTo); balErr != nil || !amountIs(balance, transferToBefore) {
				t.Fatalf("rejected transfer changed the zero address balance: %v (err %v), want %d", balance, balErr, transferToBefore)
			}
		} else {
			if err != nil {
				t.Fatalf("Transfer to a generated near-zero recipient: %v", err)
			}
			if balance, balErr := repo.GetAccountBalance(symbol, owner); balErr != nil || !amountIs(balance, ownerBefore-transferAmount) {
				t.Fatalf("sender balance = %v (err %v), want %d", balance, balErr, ownerBefore-transferAmount)
			}
			if balance, balErr := repo.GetAccountBalance(symbol, transferTo); balErr != nil || !amountIs(balance, transferToBefore+transferAmount) {
				t.Fatalf("recipient balance = %v (err %v), want %d", balance, balErr, transferToBefore+transferAmount)
			}
		}
	})
}
