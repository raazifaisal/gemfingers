package runtime

// The approval page for the owner's phone listens on PhonePort of this computer.
// Tailscale shows it to the owner's devices at PhoneAddressPort. PhonePort is
// above 7705, where the MCP server may move when its own port is busy.
const (
	PhonePort        = 7710
	PhoneAddressPort = 8444
)

// ownerPorts stay closed for commands also while nobody listens there and when
// allow-ports names them. A command that takes one of them after a crash could
// show a false page under the address that the owner trusts.
var ownerPorts = []int{PhonePort, PhoneAddressPort}
