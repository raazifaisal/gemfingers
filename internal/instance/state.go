package instance

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gemfingers/internal/i18n"
	"gemfingers/internal/trust"
)

// State is what a running server tells the panel, with the control command "state".
// The panel shows all of it, so no token, password, or value of a secret file is in
// it. What Gemini, a client, or a file wrote is cut, and has no character that a
// terminal obeys.
type State struct {
	Connect   string `json:"connect"`
	Workspace string `json:"workspace"`
	// Served are the folders between which Gemini can choose, with Workspace.
	Served    []string `json:"served,omitempty"`
	Switching bool     `json:"switching,omitempty"` // It starts again for another project in a moment.
	Address   string   `json:"address"`             // For Gemini, or in local mode for the programs of this computer.
	Console   string   `json:"console"`
	Steps     []Step   `json:"steps,omitempty"` // The last calls of Gemini, the newest one first.

	Level string    `json:"level"`
	Until time.Time `json:"until,omitzero"` // Zero: the level has no end.
	Next  string    `json:"next,omitempty"` // The level after that.
	// What a step to look ends, and what a step to build ends.
	Stops      Commands `json:"stops"`
	StopsBuild Commands `json:"stopsBuild"`

	Apps    Apps      `json:"apps"`
	Pairing time.Time `json:"pairing,omitzero"` // Until when a new app can connect. Zero: pairing is closed.
	Auto    bool      `json:"auto,omitempty"`   // The new app needs only the address.
	// Approved: the owner has let an app in that does not have its access yet.
	Approved bool     `json:"approved,omitempty"`
	Asking   []Asking `json:"asking,omitempty"`
	Page     Page     `json:"page"`

	Waiting Requests `json:"waiting"`
	Touch   bool     `json:"touch,omitempty"` // The owner can approve in the app, with Touch ID.
	Running Commands `json:"running"`
	Blocked int      `json:"blocked"` // Internet addresses that commands tried and did not get.
	Files   int      `json:"files"`   // Instruction files that the owner has not accepted.

	Log     string   `json:"log,omitempty"`     // The path of the call log. Empty: it is off.
	Changed []string `json:"changed,omitempty"` // The settings that this server does not use before its next start.
}

// N is the full number in each of these lists. First has at most MostItems, and
// MostCommands for commands: control cuts an answer at maxAnswer.
type (
	// Step is one of them. End is zero while it runs.
	Step struct {
		Start  time.Time `json:"start"`
		End    time.Time `json:"end,omitzero"`
		Tool   string    `json:"tool"`
		Text   string    `json:"text,omitempty"`
		Failed bool      `json:"failed,omitempty"`
	}
	// Commands are running commands, one line of each.
	Commands struct {
		N     int      `json:"n"`
		First []string `json:"first,omitempty"`
	}
	// Apps are the connected apps.
	Apps struct {
		N     int   `json:"n"`
		First []App `json:"first,omitempty"`
	}
	// App is one of them. Used is zero when it never made a request.
	App struct {
		ID    string    `json:"id"`
		Name  string    `json:"name"`
		Since time.Time `json:"since"`
		Used  time.Time `json:"used,omitzero"`
	}
	// Asking is an app that wants to connect. The owner approves it with the ID and
	// the code that were on his screen. Its name is only what it says about itself.
	Asking struct {
		ID    string    `json:"id"`
		Code  string    `json:"code"`
		Name  string    `json:"name"`
		Host  string    `json:"host"` // Where the access goes.
		Since time.Time `json:"since"`
	}
	// Requests wait for the owner.
	Requests struct {
		N     int       `json:"n"`
		First []Request `json:"first,omitempty"`
	}
	// Request is one of them: its kind, such as "command", and its first line.
	// Why is what Gemini says that the request is for.
	Request struct {
		ID   string `json:"id,omitempty"`
		Why  string `json:"why,omitempty"`
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
)

// Detail is all of one request, for the owner who decides. Unlike in the state, its text
// is whole and can have a secret in it: he must see exactly what runs.
type Detail struct {
	ID     string   `json:"id"`
	Kind   string   `json:"kind"`
	Why    string   `json:"why,omitempty"`    // The words of Gemini.
	Before []string `json:"before,omitempty"` // Its last steps before this, the oldest one first.
	Reason string   `json:"reason,omitempty"` // Why the server asks.
	Folder string   `json:"folder"`
	Text   string   `json:"text"`
	Hash   string   `json:"hash"` // The answer of the owner is only for this.
}

// Keys are what the command "pair" makes for Gemini when it gets json=1.
type Keys struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
}

// Page is the approval page for the phone.
type Page struct {
	Wanted  bool   `json:"wanted"`            // The server started with approval-page=tailnet.
	Address string `json:"address,omitempty"` // Empty while the page is off.
	Why     string `json:"why,omitempty"`     // Why it is off.
	Ready   bool   `json:"ready"`             // A phone can approve now.
}

const (
	// MostItems is how many entries of a list are in the state.
	MostItems = 20
	// MostCommands is the same for a list of commands. The panel shows no more.
	MostCommands = 5
	// MostLetters is the longest text of one entry.
	MostLetters = 160
	// MostDetail is the longest JSON of a Detail, in bytes. See maxAnswer.
	MostDetail = 60 << 10
)

// OneLine makes a text of somebody else fit for the state and for one line of a
// terminal. It keeps the first line that is not empty.
func OneLine(text string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return cut(strings.Join(strings.Fields(trust.Visible([]byte(first))), " "), MostLetters)
}

func cut(text string, most int) string {
	if letters := []rune(text); len(letters) > most {
		return string(letters[:most-1]) + "…"
	}
	return text
}

// JSON is the answer to the command "state".
func (s State) JSON() (string, error) { return inJSON(s) }

// JSON is the answer to the command "request".
func (d Detail) JSON() (string, error) { return inJSON(d) }

func inJSON(what any) (string, error) {
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false) // "<U+001B>" is short, and "\u003cU+001B\u003e" is not.
	err := encoder.Encode(what)
	return strings.TrimSpace(out.String()), err
}

// ErrOldServer means that the running server is older than this program and does
// not know the command.
var ErrOldServer = errors.New("the running server is from an older version")

// AskState asks the running server. ErrNoControl means that no server answers.
func AskState(limit time.Duration) (State, error) {
	text, err := ControlFor(limit, "state", nil)
	if errors.Is(err, ErrNoControl) {
		return State{}, err
	}
	var s State
	if err != nil || json.Unmarshal([]byte(text), &s) != nil { // "state" itself never fails.
		return State{}, ErrOldServer
	}
	return s, nil
}

// LevelEnd says when a level ends and what follows, or nothing when it has no end.
func LevelEnd(until time.Time, next string) string {
	if until.IsZero() {
		return ""
	}
	left := max(0, time.Until(until)).Round(time.Minute)
	return i18n.T("level.until", map[string]any{
		"at": until.Local().Format("15:04"), "left": fmt.Sprintf("%d:%02d h", int(left.Hours()), int(left.Minutes())%60), "next": next,
	})
}
