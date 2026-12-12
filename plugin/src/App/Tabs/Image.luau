--!strict
local getFilterOptions = require("../GetFilterOptions")
local reuploadIds = require("../ReuploadIds")
local UiLibrary = require("../../UiLibrary")
local Selection = game:GetService("Selection")

local imageClasses = {
	"Image",
	"StringValue",
	"NumberValue",
	"IntValue",
	"LuaSourceContainer",
	"Decal",
	"Texture",
	"ImageLabel",
	"ImageButton",
	"ParticleEmitter",
	"Trail",
	"Beam",
	"Fire",
	"Smoke",
	"SurfaceAppearance",
	"Sky",
	"MeshPart",
	"SpecialMesh",
}

return function(ui: UiLibrary.Ui, plugin: Plugin)
	local tab = ui:CreateTab("Image")

	tab:CreateButton("Reupload", function()
		local filter = getFilterOptions(plugin, game:GetDescendants())
		for _, className in imageClasses do
			table.insert(filter.WhitelistedInstances, className)
		end
		reuploadIds(plugin, ui, filter, "Image", _G.getPlaceList())
	end)

	tab:CreateButton("Reupload Selected", function()
		local filter = {
			WhitelistedInstances = imageClasses,
			Instances = Selection:Get(),
		}
		reuploadIds(plugin, ui, filter, "Image", _G.getPlaceList())
	end)
end
