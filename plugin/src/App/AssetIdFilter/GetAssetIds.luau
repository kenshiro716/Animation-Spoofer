--!strict
local NUMBER_ONLY_FILTER = "%d+"

export type FilterOptions = {
    WhitelistedInstances: { string },
    Instances: { Instance },
}

local function isValidId(id: number): boolean
	if id == 0 or id % 1 ~= 0 then return false end

	local idLength = math.floor(math.log10(math.abs(id))) + 1
	return idLength >= 7 and idLength <= 15 -- 7 is minimum length requirement for develop get assets info endpoint do not change
end

local function getId(filteredInstance: Instance, possibleId: any): { [number]: { Instance } }
    local id = tonumber(possibleId)
    if not id or not isValidId(id) then return {} end

    return { [id] = { filteredInstance } }
end

local function getStringIds(filteredInstance: Instance, str: string): { [number]: { Instance } }
    local idMap = {}
	for matchedString in string.gmatch(str, "%d+") do
		local id = tonumber(matchedString)
		if not id or idMap[id] or not isValidId(id) then continue end

		idMap[id] = { filteredInstance }
	end
    return idMap
end

local function getAnimationId(animation: Animation): { [number]: { Instance } }
    return getId(animation, string.match(animation.AnimationId, NUMBER_ONLY_FILTER))
end

local function getSoundId(sound: Sound): { [number]: { Instance } }
    return getId(sound, string.match(sound.SoundId, NUMBER_ONLY_FILTER))
end 

local function getScriptIds(scriptInstance: Script | LocalScript | ModuleScript): { [number]: { Instance } }
    return getStringIds(scriptInstance, scriptInstance.Source)
end

local imageContextTokens = {
    "image", "texture", "decal", "colormap", "metalnessmap", "normalmap",
    "roughnessmap", "skybox", "thumbnail", "icon", "portrait", "banner", "logo",
}

local function getImageScriptIds(scriptInstance: LuaSourceContainer): { [number]: { Instance } }
    local source = scriptInstance.Source
    local lowerSource = string.lower(source)
    local idMap = {}

    local function addId(digits: string)
        local id = tonumber(digits)
        if id and isValidId(id) and not idMap[id] then
            idMap[id] = { scriptInstance }
        end
    end

    -- Collect Roblox asset URLs anywhere in the source. The backend verifies the
    -- asset type, so this also finds image IDs stored in shared modules/constants.
    for _, marker in { "rbxassetid://", "asset/?id=", "assetid=" } do
        local cursor = 1
        while true do
            local markerStart = string.find(lowerSource, marker, cursor, true)
            if not markerStart then break end
            local digitStart = markerStart + #marker
            local digits = string.match(string.sub(source, digitStart, digitStart + 19), "^(%d+)")
            if digits then
                addId(digits)
                cursor = digitStart + #digits
            else
                cursor = digitStart
            end
        end
    end

    local hasImageContext = false
    for _, token in imageContextTokens do
        if string.find(lowerSource, token, 1, true) then
            hasImageContext = true
            break
        end
    end
    if hasImageContext then
        local cursor = 1
        while true do
            local startAt, endAt, digits = string.find(source, "(%d+)", cursor)
            if not startAt then break end
            local id = tonumber(digits)
            if id and isValidId(id) then
                local context = string.sub(lowerSource, math.max(1, startAt - 128), math.min(#lowerSource, endAt + 128))
                for _, token in imageContextTokens do
                    if string.find(context, token, 1, true) then
                        addId(digits)
                        break
                    end
                end
            end
            cursor = endAt + 1
        end
    end
    return idMap
end

local function getStringValueIds(strValue: StringValue): { [number]: { Instance } }
    return getStringIds(strValue, strValue.Value)
end

local function getNumberValueId(numValue: NumberValue | IntValue): { [number]: { Instance } }
    return getId(numValue, numValue.Value)
end

local function getCharacterMesh(characterMesh: CharacterMesh): { [number]: { Instance } }
    return getId(characterMesh, characterMesh.MeshId)
end

local function getMeshPart(meshPart: MeshPart): { [number]: { Instance } }
    return getId(meshPart, string.match(meshPart.MeshId, NUMBER_ONLY_FILTER))
end

local function getSpecialMesh(specialMesh: SpecialMesh): { [number]: { Instance } }
    return getId(specialMesh, string.match(specialMesh.MeshId, NUMBER_ONLY_FILTER))
end

local merge: (originalIdMap: { [number]: { Instance } }, otherIdMap: { [number]: { Instance } }) -> ()

local imageProperties: { [string]: { string } } = {
    Decal = { "Texture" },
    Texture = { "Texture" },
    ImageLabel = { "Image" },
    ImageButton = { "Image" },
    ParticleEmitter = { "Texture" },
    Trail = { "Texture" },
    Beam = { "Texture" },
    Fire = { "Texture" },
    Smoke = { "Texture" },
    SurfaceAppearance = { "ColorMap", "MetalnessMap", "NormalMap", "RoughnessMap" },
    Sky = { "SkyboxBk", "SkyboxDn", "SkyboxFt", "SkyboxLf", "SkyboxRt", "SkyboxUp" },
    MeshPart = { "TextureID" },
    SpecialMesh = { "TextureId" },
}

local function getImageIds(instance: any): { [number]: { Instance } }
    local idMap = {}
    local properties = imageProperties[instance.ClassName]
    if not properties then return idMap end
    for _, propertyName in properties do
        local success, value = pcall(function()
            return instance[propertyName]
        end)
        if not success then continue end

        local imageUri: string?
        if typeof(value) == "string" then
            imageUri = value
        elseif typeof(value) == "Content" then
            local uriSuccess, uri = pcall(function()
                return value.Uri
            end)
            if uriSuccess and typeof(uri) == "string" then
                imageUri = uri
            end
        end
        if imageUri then merge(idMap, getStringIds(instance, imageUri)) end
    end
    return idMap
end

local function getMeshPartImageIds(meshPart: MeshPart): { [number]: { Instance } }
    local idMap = getMeshPart(meshPart)
    merge(idMap, getImageIds(meshPart))
    return idMap
end

local function getSpecialMeshImageIds(specialMesh: SpecialMesh): { [number]: { Instance } }
    local idMap = getSpecialMesh(specialMesh)
    merge(idMap, getImageIds(specialMesh))
    return idMap
end

local instanceIdGetters: { [string]: (instance: any) -> { [number]: { Instance } } } = {
    Animation = getAnimationId,
    Sound = getSoundId,

    NumberValue = getNumberValueId,
    IntValue = getNumberValueId,
    StringValue = getStringValueIds,

    CharacterMesh = getCharacterMesh,
    MeshPart = getMeshPart,
    SpecialMesh = getSpecialMesh,
}

for className in imageProperties do
    instanceIdGetters[className] = getImageIds
end
instanceIdGetters.MeshPart = getMeshPartImageIds
instanceIdGetters.SpecialMesh = getSpecialMeshImageIds

local function createFilterMap(instanceFilter: { string }): {[string]: (instance: Instance) -> { [number]: { Instance } }}
    local filterMap = {} :: any -- yes my code getting lazy i apologize... v2.0.0 will do good code
    local imageScan = table.find(instanceFilter, "Image") ~= nil
    for _, className in instanceFilter do
        if className == "LuaSourceContainer" then
            local scriptGetter = if imageScan then getImageScriptIds else getScriptIds
            filterMap["LocalScript"] = scriptGetter
            filterMap["ModuleScript"] = scriptGetter
            filterMap["Script"] = scriptGetter
        elseif className == "Image" then
            for imageClass in imageProperties do
                filterMap[imageClass] = getImageIds
            end
        else
            assert(instanceIdGetters[className], `{className} is not a supported instance`)
            filterMap[className] = instanceIdGetters[className]
        end
    end
    return filterMap
end

merge = function(originalIdMap: { [number]: { Instance } }, otherIdMap: { [number]: { Instance } })
    for id, instanceArray in otherIdMap do
        local idInstances = originalIdMap[id]
        if not idInstances then
            originalIdMap[id] = instanceArray
            continue
        end

        for _, instance in instanceArray do
            if table.find(idInstances, instance) then continue end
            table.insert(idInstances :: { any }, instance)
        end
    end
end

return function(filterOptions: FilterOptions): { [number]: { Instance } }
    local idMap = {}
    local filterMap = createFilterMap(filterOptions.WhitelistedInstances)
    for _, instance in filterOptions.Instances do
        local className = instance.ClassName
        local parseId = filterMap[className]
        if not parseId then continue end

        merge(idMap, parseId(instance))
    end
    return idMap
end
