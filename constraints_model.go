package gogenconf

// ComposeModelWithPolicy performs schema-directed ordered composition and verifies
// all trusted policy constraints against both the raw layers and effective result,
// automatically propagating model Sensitive field metadata to policy redaction.
func ComposeModelWithPolicy(model *Model, layers []SourceLayer, opts CompositionOptions, policy *PolicyEnvelope) (*ModelComposeResult, error) {
	res, err := ComposeModel(model, layers, opts)
	if err != nil {
		return nil, err
	}
	if policy != nil {
		effectivePolicy := CombinePolicies(policy)
		if model != nil && model.Root != nil {
			sens := map[string]bool{}
			collectSensitivePaths(model.Root, "", sens, map[*TypeModel]bool{})
			for p := range sens {
				effectivePolicy.MarkSensitive(p)
			}
		}
		if err := effectivePolicy.Enforce(res.Document, layers); err != nil {
			return nil, err
		}
	}
	return res, nil
}
