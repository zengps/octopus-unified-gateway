package relay

import (
    "encoding/json"
    "fmt"
    "strings"

    "github.com/bestruirui/octopus/internal/model"
    "github.com/tidwall/gjson"
    "github.com/tidwall/sjson"
)

// renderBodyValue follows AxonHub renderOverrideValue without template rendering.
// A quoted JSON string remains a literal string: only object/array/numeric and
// true/false/null spellings trigger JSON decoding in the reference.
func renderBodyValue(raw string) any {
    trimmed:=strings.TrimSpace(raw)
    if trimmed=="" { return raw }
    first:=trimmed[0]
    if first=='{' || first=='[' || first=='-' || (first>='0' && first<='9') || trimmed=="true" || trimmed=="false" || trimmed=="null" {
        var value any
        if json.Unmarshal([]byte(trimmed),&value)==nil { return value }
    }
    return raw
}

func applyBodyOperation(body []byte,operation model.BodyOperation) ([]byte,error) {
    if operation.Path=="" { return nil,fmt.Errorf("body operation path is empty") }
    if strings.Contains(operation.Value,"{{") { return nil,fmt.Errorf("body operation templates are not supported") }
    switch operation.Op {
    case "delete":
        return sjson.DeleteBytes(body,operation.Path)
    case "set":
        if operation.Value=="__AXONHUB_CLEAR__" { return sjson.DeleteBytes(body,operation.Path) }
        return sjson.SetBytes(body,operation.Path,renderBodyValue(operation.Value))
    case "array_prepend":
        current:=gjson.GetBytes(body,operation.Path)
        if current.Exists() && !current.IsArray() { return nil,fmt.Errorf("path %q is not an array",operation.Path) }
        value:=renderBodyValue(operation.Value)
        inserted,spread:=value.([]any)
        if !spread { inserted=[]any{value} }
        previous:=current.Array()
        items:=make([]json.RawMessage,0,len(inserted)+len(previous))
        for _,item:=range inserted {
            encoded,err:=json.Marshal(item)
            if err!=nil { return nil,err }
            items=append(items,encoded)
        }
        for _,item:=range previous { items=append(items,json.RawMessage(item.Raw)) }
        return sjson.SetBytes(body,operation.Path,items)
    default:
        return nil,fmt.Errorf("unsupported body operation %q",operation.Op)
    }
}
