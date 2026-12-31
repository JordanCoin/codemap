namespace Shop.Domain.Abstractions;

public interface IDiscountPolicy
{
    Money Apply(Order order, Money total);
}
