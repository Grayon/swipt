package libSwipt

type SwipletWebValue struct {
	Data    []byte
	IsData  bool
	JSON    string
	Failure string
}

type SwipletWebCompletion interface {
	Done(value *SwipletWebValue)
}
