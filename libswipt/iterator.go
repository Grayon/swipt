package libSwipt

import "github.com/sagernet/sing/common"

type StringIterator interface {
	Len() int32
	HasNext() bool
	Next() string
}

type LocalizedNameIterator interface {
	Len() int32
	HasNext() bool
	Next() *LocalizedName
}

type SwipletActionIterator interface {
	Len() int32
	HasNext() bool
	Next() *SwipletAction
}

type RepositorySwipletIterator interface {
	Len() int32
	HasNext() bool
	Next() *RepositorySwiplet
}

var (
	_ StringIterator            = (*iterator[string])(nil)
	_ LocalizedNameIterator     = (*iterator[*LocalizedName])(nil)
	_ SwipletActionIterator     = (*iterator[*SwipletAction])(nil)
	_ RepositorySwipletIterator = (*iterator[*RepositorySwiplet])(nil)
)

type iterator[T any] struct {
	values []T
}

func newIterator[T any](values []T) *iterator[T] {
	return &iterator[T]{values}
}

func (i *iterator[T]) Len() int32 {
	return int32(len(i.values))
}

func (i *iterator[T]) HasNext() bool {
	return len(i.values) > 0
}

func (i *iterator[T]) Next() T {
	if len(i.values) == 0 {
		return common.DefaultValue[T]()
	}
	nextValue := i.values[0]
	i.values = i.values[1:]
	return nextValue
}
