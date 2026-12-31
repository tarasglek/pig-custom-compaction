// Test-only provider and router. All routes point to the local fake HTTP server.
package fixture

import (
	"encoding/json"
	"os"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

func Extension() *sdk.Extension {
	ext := sdk.New("fixture")
	var cfg sdk.ProviderConfig
	if err := json.Unmarshal([]byte(os.Getenv("TEST_PROVIDER")), &cfg); err != nil {
		panic(err)
	}
	ext.RegisterProvider("pe", cfg)
	err := ext.RegisterVirtualModel(sdk.VirtualModel{
		Provider: "router", ID: "auto", Name: "Auto",
		Route: func(ctx sdk.Context, _ sdk.ModelRouteRequest) (sdk.ModelRoute, error) {
			model, err := ctx.ModelRegistry().Find("pa", "expensive")
			return sdk.ModelRoute{Model: model, ThinkingLevel: "off"}, err
		},
	})
	if err != nil {
		panic(err)
	}
	if os.Getenv("TEST_DUPLICATE") == "1" {
		_, err := ext.Events().On("secret-fence:scrub", func(ctx sdk.Context, data any) error {
			return ctx.Events().Emit("secret-fence:scrubbed", data)
		})
		if err != nil {
			panic(err)
		}
	}
	return ext
}
