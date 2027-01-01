namespace Shop.Domain.Abstractions;

public interface IEventHandler<in TEvent>
{
    void Handle(TEvent e);
}
