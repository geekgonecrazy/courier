package mailsync

import "fmt"

// xoauth2Mech is the SASL mechanism name of Google's IMAP login.
const xoauth2Mech = "XOAUTH2"

// xoauth2Client is the client side of SASL XOAUTH2: the login Google's IMAP
// server accepts in place of a password (github.com/emersion/go-sasl has no
// XOAUTH2, only OAUTHBEARER, which Gmail does not offer). The whole exchange
// is one initial response:
//
// user=<address>^auth=Bearer <access token>^^
//
// where ^ is the ASCII SOH character (0x01), as at
// https://developers.google.com/workspace/gmail/imap/xoauth2
type xoauth2Client struct {
	username    string
	accessToken string
	// refusal is the status Google sent back with a refused token, for the
	// error message.
	refusal string
}

func newXOAuth2Client(username, accessToken string) *xoauth2Client {
	return &xoauth2Client{username: username, accessToken: accessToken}
}

// xoauth2Response is the SASL initial response for a user and a token.
func xoauth2Response(username, accessToken string) []byte {
	return []byte("user=" + username + "\x01auth=Bearer " + accessToken + "\x01\x01")
}

func (c *xoauth2Client) Start() (string, []byte, error) {
	if c.username == "" || c.accessToken == "" {
		return "", nil, fmt.Errorf("XOAUTH2 needs a username and an access token")
	}
	return xoauth2Mech, xoauth2Response(c.username, c.accessToken), nil
}

// Next answers the challenge Google sends when it refuses the token (a
// base64 JSON status such as {"status":"401","schemes":"Bearer",...}) with
// an empty response, which makes the server finish with NO instead of
// waiting for more. The status is kept for the error message; it holds no
// secret.
func (c *xoauth2Client) Next(challenge []byte) ([]byte, error) {
	if len(challenge) > 0 && len(c.refusal) == 0 {
		c.refusal = string(challenge)
	}
	return []byte{}, nil
}
